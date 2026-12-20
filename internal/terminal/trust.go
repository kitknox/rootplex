package terminal

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

// Policies come only from the local configuration. No token, environment
// variable, program report or saved session can add a rule.
type trustRule struct {
	program                *ProgramPolicy
	name, path, root       string
	args                   []argument
	except, restart        []string
	bare, detect, exactDir bool
	flags                  map[string][]string
	env                    map[string][]string
}

type argument struct {
	literal  string
	uuid, id bool
}

var programSessionID = regexp.MustCompile(`^[A-Za-z0-9_]{1,128}$`)

var canonicalUUID = regexp.MustCompile(`(?i)^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

func parseArguments(v any) ([]argument, error) {
	var words []any
	switch a := v.(type) {
	case []string:
		for _, s := range a {
			words = append(words, s)
		}
	case []any:
		words = a
	case object:
		if len(a) == 0 {
			return nil, nil
		}
		return nil, errors.New("args needs an ordered list")
	default:
		return nil, errors.New("args needs an ordered list")
	}
	if len(words) > 255 {
		return nil, errors.New("too many argument constraints")
	}
	out := make([]argument, len(words))
	for i, word := range words {
		if s, ok := word.(string); ok && safeText(s) {
			out[i].literal = s
		} else if matcher, ok := word.(object); ok && len(matcher) == 1 && matcher["match"] == "uuid" {
			out[i].uuid = true
		} else if ok && len(matcher) == 1 && matcher["match"] == "id" {
			out[i].id = true
		} else {
			return nil, errors.New("args accepts literal strings, UUIDs and session IDs")
		}
	}
	return out, nil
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
		case "program":
			r.program, _ = m[k].(*ProgramPolicy)
			if err := r.program.validate(); err != nil {
				return r, err
			}
		case "name", "path", "cwd", "args", "bare", "flags", "detect", "except", "env", "restart", "exact_dir":
		default:
			return r, fmt.Errorf("unknown trust field %q", k)
		}
	}
	r.name, _ = m["name"].(string)
	r.path, _ = m["path"].(string)
	r.root, _ = m["cwd"].(string)
	if r.name == "" || !safeText(r.name) {
		return r, errors.New("trust needs a rule name")
	}
	if !absolute(r.path) || !absolute(r.root) {
		return r, errors.New("trust needs clean absolute path and cwd values")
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
	if raw, exists := m["exact_dir"]; exists {
		var ok bool
		if r.exactDir, ok = raw.(bool); !ok {
			return r, errors.New("exact_dir must be a boolean")
		}
	}
	if raw, exists := m["args"]; exists {
		var err error
		r.args, err = parseArguments(raw)
		if err != nil {
			return r, err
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
	for _, field := range []struct {
		name string
		dst  *[]string
	}{{"except", &r.except}, {"restart", &r.restart}} {
		raw, set := m[field.name]
		if !set {
			continue
		}
		// Lua has only one representation for empty tables and lists.
		if table, ok := raw.(object); ok && len(table) == 0 {
			raw = []string{}
		}
		args, err := stringsOf(raw)
		if err != nil || args == nil || len(args) > 255 {
			return r, fmt.Errorf("%s needs a list of up to 255 strings", field.name)
		}
		for _, v := range args {
			if !safeText(v) || field.name == "except" && v == "" {
				return r, fmt.Errorf("invalid %s argument", field.name)
			}
		}
		*field.dst = slices.Clone(args)
	}
	if r.excluded(r.restart) {
		return r, errors.New("restart arguments contain an excluded word")
	}
	if r.program != nil {
		if !r.bare || filepath.Base(r.path) != r.program.Name || r.restart != nil || len(r.flags) != 0 || m["env"] != nil {
			return r, errors.New("inconsistent program resume policy")
		}
		if key := r.program.Setting; key != "" {
			r.env = map[string][]string{key: {}}
		}
	}
	if raw, set := m["env"]; set {
		env, ok := raw.(object)
		if !ok || len(env) > 16 {
			return r, errors.New("env needs a table of up to 16 application settings")
		}
		r.env = make(map[string][]string, len(env))
		for name, v := range env {
			values, err := stringsOf(v)
			if !profileName.MatchString(name) || reservedProfile.MatchString(name) || len(name) > 64 || err != nil || len(values) == 0 {
				return r, fmt.Errorf("invalid application setting or allowed values for %q", name)
			}
			for _, value := range values {
				if !profileValue.MatchString(value) {
					return r, errors.New("resume settings require literal profile names")
				}
			}
			r.env[name] = slices.Clone(values)
		}
	}
	return r, nil
}

// Resume can restore only literal application labels. Environment names
// that affect executable lookup, initialization or code loading are excluded.
var (
	profileName     = regexp.MustCompile(`^[A-Z][A-Z0-9_]*_(PROFILE|WORKSPACE|PROJECT|LANGUAGE|COLOR|THEME|REGION)$`)
	reservedProfile = regexp.MustCompile(`^(BASH|SHELL|ZSH|FISH|KSH|ENV|PATH|LD|DYLD|GO|CGO|LUA|PYTHON|PERL|RUBY|NODE|JAVA|GIT|SSH|XDG|TERM|GHOSTTY|ROOTPLEX|REX|OSC7577)_`)
	profileValue    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// ValidateTrust checks configuration syntax even when a project is offline.
func ValidateTrust(m object) error { _, err := parseRule(m); return err }

// TrustAvailability reports why a well-formed policy would be inactive.
func TrustAvailability(m object) error {
	r, err := parseRule(m)
	if err != nil {
		return err
	}
	return r.activate()
}

func (r *trustRule) activate() error {
	if info, err := os.Stat(r.path); err != nil || !info.Mode().IsRegular() || syscall.Access(r.path, 1) != nil {
		return errors.New("trusted executable is unavailable")
	}
	root, err := filepath.EvalSymlinks(r.root)
	if err != nil {
		return errors.New("trusted working directory is unavailable")
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() || syscall.Access(root, 1) != nil {
		return errors.New("trusted working directory is inaccessible")
	}
	r.root = root
	return nil
}

func parseRules(raw []object) ([]trustRule, error) {
	var rules []trustRule
	for _, m := range raw {
		r, err := parseRule(m)
		if err != nil {
			return nil, err
		}
		if r.activate() == nil {
			rules = append(rules, r)
		}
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
	if len(cmd) == 0 || r.program != nil && cmd[0] != r.program.Name && !(r.program.Name == "codex" && cmd[0] == r.path) {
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
	if r.program == nil && r.excluded(cmd[1:]) {
		return "", "word_excepted"
	}
	if len(cmd)-1 < len(r.args) {
		return "", "flags_differ"
	}
	for i, arg := range r.args {
		if arg.uuid && !canonicalUUID.MatchString(cmd[i+1]) || arg.id && !programSessionID.MatchString(cmd[i+1]) || !arg.uuid && !arg.id && cmd[i+1] != arg.literal {
			if r.program != nil {
				return "", "no_rule"
			}
			return "", "flags_differ"
		}
	}
	extra := cmd[1+len(r.args):]
	if r.program != nil && (len(r.program.Flags) > 0 || r.program.Name == "codex" && slices.Equal(extra, []string{"--no-daemon"})) {
		extra = nil
	}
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
	if err != nil || !filepath.IsLocal(rel) || r.exactDir && rel != "." {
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

func (r trustRule) excluded(argv []string) bool {
	for _, w := range r.except {
		if slices.Contains(argv, w) {
			return true
		}
	}
	return false
}

func (r trustRule) command(reported []string) []string {
	if r.restart != nil {
		return append([]string{reported[0]}, r.restart...)
	}
	return reported
}

func (r trustRule) validEnvironment(env object) bool {
	if r.program != nil {
		if len(env) == 0 {
			return true
		}
		k := r.program.Setting
		v, ok := env[k].(string)
		return k != "" && len(env) == 1 && (env[k] == false || ok && len(v) <= 4096 && safeText(v))
	}
	if len(env) != len(r.env) {
		return false
	}
	for name, values := range r.env {
		value, ok := env[name].(string)
		if !ok || !slices.Contains(values, value) {
			return false
		}
	}
	return true
}

// ValidateResume rechecks both the original report and the resulting
// launch against current local rules before creating a new PTY.
func ValidateResume(opts object, rules []object) error {
	if !resumeUser() {
		return errors.New("resume is disabled for elevated accounts")
	}
	source, detected := opts["source"]
	for k := range opts {
		switch k {
		case "shell", "command", "reported_command", "cwd", "source", "env", "checked_except", "program_path":
		default:
			return errors.New("invalid resume options")
		}
	}
	env, validEnv := opts["env"].(object)
	_, hasEnv := opts["env"]
	if detected && source != "detected" || opts["shell"] != "none" || hasEnv && (!validEnv || len(env) == 0) {
		return errors.New("invalid resume options")
	}
	cmd, err := stringsOf(opts["command"])
	if err != nil {
		return err
	}
	reported := cmd
	if raw, ok := opts["reported_command"]; ok {
		reported, err = stringsOf(raw)
		if err != nil || len(reported) == 0 {
			return errors.New("invalid original command")
		}
	}
	checkedExcept, err := stringsOf(opts["checked_except"])
	if err != nil {
		return err
	}
	cwd, _ := opts["cwd"].(string)
	checked, err := parseRules(rules)
	if err != nil {
		return err
	}
	for _, r := range checked {
		if detected && !r.detect || !slices.Equal(r.except, checkedExcept) {
			continue
		}
		if r.program != nil && opts["program_path"] != r.path || r.program == nil && opts["program_path"] != nil {
			continue
		}
		if dir, reason := r.match(reported, cwd); reason == "" && dir == cwd && r.validRestart(reported, cmd) && r.validEnvironment(env) {
			return nil
		}
	}
	return errors.New("no current trust rule permits this command and directory")
}

func originalCommand(record object) []string {
	if cmd, ok := record["reported_command"].([]string); ok {
		return cmd
	}
	return record["command"].([]string)
}

func (t *Terminal) launchSettings(pid int, path string, rule trustRule) object {
	// A directly launched program can have protected process metadata.
	// Its starting environment was set by this terminal.
	if pid == t.cmd.Process.Pid && sameProgram(path, t.cmd.Path) {
		env := object{}
		for _, entry := range t.cmd.Env {
			key, value, _ := strings.Cut(entry, "=")
			if rule.env[key] != nil {
				env[key] = value
			}
		}
		return env
	}
	return processSettings(pid, rule.env)
}

// chooseResume re-evaluates the owner and rules whenever the records change
// and again immediately before saving. Published maps stay immutable.
func (t *Terminal) chooseResume() object {
	var launch object
	var selected object
	for i, old := range t.resume {
		rec := maps.Clone(old)
		t.resume[i] = rec
		delete(rec, "program_path")
		delete(rec, "trusted")
		delete(rec, "rule")
		delete(rec, "chosen")
		rec["untrusted_reason"] = "no_rule"
		cmd := originalCommand(rec)
		rec["command"] = cmd
		delete(rec, "reported_command")
		delete(rec, "env")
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
			p, parent := processInfo(pid)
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
			if !t.shellJob(pid, parent, detected) {
				rec["untrusted_reason"] = "wrapped"
				break
			}
			restart := rule.command(cmd)
			if len(rule.except) > 0 || rule.program != nil && len(rule.program.Flags) > 0 {
				args := processArgv(pid)
				if len(args) == 0 {
					rec["untrusted_reason"] = "launch_unreadable"
					break
				}
				if rule.excluded(args[1:]) {
					rec["untrusted_reason"] = "word_excepted"
					continue
				}
				if rule.program != nil {
					suffix, reason := rule.program.inherited(args[1:])
					if reason != "" {
						rec["untrusted_reason"] = reason
						continue
					}
					restart = append(slices.Clone(cmd[:len(rule.args)+1]), suffix...)
					if len(restart) > 256 || slices.ContainsFunc(suffix, func(v string) bool { return t.secret != "" && strings.Contains(v, t.secret) }) {
						rec["untrusted_reason"] = "flag_value"
						continue
					}
				}
			}
			var env object
			if len(rule.env) > 0 {
				env = t.launchSettings(pid, path, rule)
				if env == nil || !rule.validEnvironment(env) || containsSecret(env, t.secret) {
					rec["untrusted_reason"] = "env_not_allowed"
					continue
				}
			}
			if t.ownerBorn(pid) != born {
				rec["untrusted_reason"] = "launch_unreadable"
				break
			}
			if len(env) > 0 {
				settings := make([]string, 0, len(env))
				for _, key := range slices.Sorted(maps.Keys(env)) {
					settings = append(settings, key+"="+env[key].(string))
				}
				rec["env"] = settings
			}
			if !slices.Equal(cmd, restart) {
				rec["reported_command"] = cmd
				rec["command"] = restart
			}
			delete(rec, "untrusted_reason")
			rec["trusted"] = true
			if rule.program != nil && len(restart) > 0 && filepath.Base(restart[0]) == restart[0] {
				rec["program_path"] = rule.path
			}
			rec["rule"] = rule.name
			if launch == nil || !detected && selected["source"] == "detected" {
				selected = rec
				// Every argument has been checked. Keep the original argv
				// boundaries, including empty words and bare program names.
				launch = object{"shell": "none", "command": slices.Clone(restart), "cwd": dir}
				if rule.program != nil {
					launch["program_path"] = rule.path
				}
				if rec["reported_command"] != nil {
					launch["reported_command"] = slices.Clone(cmd)
				}
				if len(env) > 0 {
					launch["env"] = env
				} else if rule.program != nil && rule.program.Setting != "" {
					// Preserve absence if the server's own environment changes.
					launch["env"] = object{rule.program.Setting: false}
				}
				if len(rule.except) > 0 {
					// The original process is gone by restart. A changed
					// exclusion list requires a new live argument check.
					launch["checked_except"] = slices.Clone(rule.except)
				}
				if detected {
					launch["source"] = "detected"
				}
			}
			break
		}
	}
	// A client may offer an unapproved command for review. Only a rule
	// match above creates a launch that can be saved and executed.
	if selected == nil && len(t.resume) > 0 {
		selected = t.resume[0]
	}
	if selected != nil {
		selected["chosen"] = true
	}
	return launch
}

func containsSecret(env object, secret string) bool {
	if secret != "" {
		for _, value := range env {
			if s, ok := value.(string); ok && strings.Contains(s, secret) {
				return true
			}
		}
	}
	return false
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
