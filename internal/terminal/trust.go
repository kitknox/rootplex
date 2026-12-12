package terminal

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

// Policies come only from the local configuration. No token, environment
// variable, program report or saved session can add a rule.
type trustRule struct {
	name, path, root string
	args             []string
	bare, detect     bool
	flags            map[string][]string
}

func safeText(s string) bool {
	return utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}

func absolute(s string) bool {
	return safeText(s) && filepath.IsAbs(s) && filepath.Clean(s) == s
}

func parseRule(m object) (trustRule, error) {
	var r trustRule
	for k := range m {
		switch k {
		case "name", "path", "cwd", "args", "bare", "flags", "detect":
		default:
			return r, fmt.Errorf("unknown trust field %q", k)
		}
	}
	r.name, _ = m["name"].(string)
	r.path, _ = m["path"].(string)
	root, _ := m["cwd"].(string)
	if r.name == "" || !safeText(r.name) {
		return r, errors.New("trust needs a rule name")
	}
	if !absolute(r.path) || !absolute(root) {
		return r, errors.New("trust needs clean absolute path and cwd values")
	}
	if info, err := os.Stat(r.path); err != nil || !info.Mode().IsRegular() || syscall.Access(r.path, 1) != nil {
		return r, errors.New("trust path must name an executable file")
	}
	var err error
	r.root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return r, err
	}
	if info, err := os.Stat(r.root); err != nil || !info.IsDir() {
		return r, errors.New("trust cwd must name a directory")
	}
	if raw, exists := m["bare"]; exists {
		var ok bool
		if r.bare, ok = raw.(bool); !ok {
			return r, errors.New("bare must be a boolean")
		}
	}
	if raw, exists := m["detect"]; exists {
		var ok bool
		if r.detect, ok = raw.(bool); !ok {
			return r, errors.New("detect must be a boolean")
		}
	}
	if raw, exists := m["flags"]; exists {
		flags, ok := raw.(object)
		if !ok {
			return r, errors.New("flags needs a table of flag names")
		}
		r.flags = map[string][]string{}
		for key, v := range flags {
			if !safeText(key) || !strings.HasPrefix(key, "-") || strings.TrimLeft(key, "-") == "" || strings.ContainsAny(key, "= ") {
				return r, errors.New("invalid resume flag name")
			}
			if v == true {
				r.flags[key] = nil
				continue
			}
			values, e := stringsOf(v)
			if e != nil || len(values) == 0 {
				return r, errors.New("a resume flag needs true or an explicit list of allowed values")
			}
			for _, value := range values {
				if !safeText(value) || strings.HasPrefix(value, "-") {
					return r, errors.New("invalid resume flag value")
				}
			}
			r.flags[key] = slices.Clone(values)
		}
	}
	// Lua represents an empty array and an empty object with the same table.
	if table, ok := m["args"].(object); ok && len(table) == 0 {
		return r, nil
	}
	a, err := stringsOf(m["args"])
	if err != nil {
		return r, err
	}
	for _, v := range a {
		if !safeText(v) {
			return r, errors.New("invalid trust argument")
		}
	}
	r.args = slices.Clone(a)
	return r, nil
}

// ValidateTrust validates one local program resume policy.
func ValidateTrust(m object) error { _, err := parseRule(m); return err }

func parseRules(raw []object) ([]trustRule, error) {
	var rules []trustRule
	for _, m := range raw {
		r, err := parseRule(m)
		if err != nil {
			return nil, err
		}
		rules = append(rules, r)
	}
	return rules, nil
}

// When a rule opts into bare names, the server's own PATH must resolve
// the name to the configured executable. A different binary with the same
// basename never qualifies. The launch keeps argv[0] exactly as reported.
func sameProgram(a, b string) bool {
	x, e := os.Stat(a)
	if e != nil {
		return false
	}
	y, e := os.Stat(b)
	return e == nil && os.SameFile(x, y)
}

func (r trustRule) match(cmd []string, cwd string) (string, string) {
	if len(cmd) == 0 {
		return "", "no_rule"
	}
	if cmd[0] != r.path {
		if !r.bare || cmd[0] != filepath.Base(r.path) || strings.HasPrefix(cmd[0], "-") {
			return "", "no_rule"
		}
		path, err := exec.LookPath(cmd[0])
		if err != nil || !filepath.IsAbs(path) || !sameProgram(path, r.path) {
			return "", "program_differs"
		}
	}
	if len(cmd)-1 < len(r.args) || !slices.Equal(r.args, cmd[1:1+len(r.args)]) {
		return "", "flags_differ"
	}
	extra := cmd[1+len(r.args):]
	if len(extra) > 0 && len(r.flags) == 0 {
		return "", "flags_differ"
	}
	seen := map[string]bool{}
	for len(extra) > 0 {
		key, value, inline := strings.Cut(extra[0], "=")
		extra = extra[1:]
		values, ok := r.flags[key]
		if !ok || seen[key] {
			return "", "flag_not_listed"
		}
		seen[key] = true
		if values == nil {
			if inline {
				return "", "flag_value"
			}
			continue
		}
		if !inline {
			if len(extra) == 0 {
				return "", "flag_value"
			}
			value, extra = extra[0], extra[1:]
		}
		if !slices.Contains(values, value) {
			return "", "flag_value"
		}
	}
	if !absolute(cwd) {
		return "", "dir_not_allowed"
	}
	resolved, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return "", "dir_not_allowed"
	}
	rel, err := filepath.Rel(r.root, resolved)
	if err != nil || !filepath.IsLocal(rel) {
		return "", "dir_not_allowed"
	}
	// Validate the resolved directory relative to a confined directory
	// handle. Never save or execute using the report's symlink spelling.
	root, err := os.OpenRoot(r.root)
	if err != nil {
		return "", "dir_not_allowed"
	}
	defer root.Close()
	info, err := root.Stat(rel)
	if err != nil || !info.IsDir() || syscall.Access(resolved, 1) != nil {
		return "", "dir_not_allowed"
	}
	return resolved, ""
}

// ValidateResume rechecks the full launch description against current local
// rules. Restore accepts no environment, initial input, or shell text.
func ValidateResume(opts object, rules []object) error {
	if !resumeUser() {
		return errors.New("resume is disabled for elevated accounts")
	}
	source, detected := opts["source"]
	if detected && (source != "detected" || len(opts) != 4) || !detected && len(opts) != 3 || opts["shell"] != "none" {
		return errors.New("invalid resume options")
	}
	cmd, err := stringsOf(opts["command"])
	if err != nil {
		return err
	}
	cwd, _ := opts["cwd"].(string)
	checked, err := parseRules(rules)
	if err != nil {
		return err
	}
	for _, r := range checked {
		if detected && !r.detect {
			continue
		}
		if dir, reason := r.match(cmd, cwd); reason == "" && dir == cwd {
			return nil
		}
	}
	return errors.New("no current trust rule permits this command and directory")
}

// chooseResume re-evaluates the owner and rules whenever the records change
// and again immediately before saving. Published maps stay immutable.
func (t *Terminal) chooseResume() object {
	var launch object
	for i, old := range t.resume {
		rec := maps.Clone(old)
		t.resume[i] = rec
		delete(rec, "trusted")
		delete(rec, "rule")
		delete(rec, "chosen")
		rec["untrusted_reason"] = "no_rule"
		cmd, _ := rec["command"].([]string)
		cwd, _ := rec["cwd"].(string)
		owner := rec["owner"].(object)
		pid := owner["pid"].(int)
		detected := rec["source"] == "detected"
		for _, rule := range t.trust {
			if detected && !rule.detect {
				continue
			}
			dir, why := rule.match(cmd, cwd)
			if why != "" {
				if why != "no_rule" {
					rec["untrusted_reason"] = why
				}
				continue
			}
			p, _ := processInfo(pid)
			path, _ := p["path"].(string)
			born := t.ownerBorn(pid)
			if p == nil || path == "" || p["user_id"] != os.Geteuid() || born == 0 || born != t.resumeSeen[pid].born {
				rec["untrusted_reason"] = "launch_unreadable"
				break
			}
			if !sameProgram(path, rule.path) {
				rec["untrusted_reason"] = "program_differs"
				break
			}
			delete(rec, "untrusted_reason")
			rec["trusted"] = true
			rec["rule"] = rule.name
			if launch == nil {
				rec["chosen"] = true
				// Every argument has been checked. Keep the original argv
				// boundaries, including empty words and bare program names.
				launch = object{"shell": "none", "command": slices.Clone(cmd), "cwd": dir}
				if detected {
					launch["source"] = "detected"
				}
			}
			break
		}
	}
	return launch
}

// SetTrust replaces all local rules. An invalid configuration fails closed.
func (t *Terminal) SetTrust(raw []object) {
	rules, _ := parseRules(raw)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.trust = rules
	if t.term != nil {
		t.refreshDetection()
	}
	if len(t.resume) != 0 {
		prev := slices.Clone(t.resume)
		t.chooseResume()
		if !reflect.DeepEqual(prev, t.resume) {
			t.emitResume("rules_changed")
		}
	}
}

// ResumeOptions returns one validated direct-exec launch or nil if this
// terminal should restore as an ordinary shell.
func (t *Terminal) ResumeOptions() object {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.term == nil || t.lastExit != nil || len(t.trust) == 0 {
		return nil
	}
	t.refreshDetection()
	return t.chooseResume()
}
