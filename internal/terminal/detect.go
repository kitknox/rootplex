package terminal

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func splitArgv(raw []byte) []string {
	if len(raw) < 2 || raw[len(raw)-1] != 0 {
		return nil
	}
	args := strings.Split(string(raw[:len(raw)-1]), "\x00")
	if len(args) > 256 || args[0] == "" {
		return nil
	}
	for _, word := range args {
		if !safeText(word) {
			return nil
		}
	}
	return args
}

// Relaunching a job directly would otherwise silently discard a wrapper
// or sandbox. Explicit reports can cross a chain of interactive shells.
func (t *Terminal) shellJob(pid, parent int, direct bool) bool {
	if pid == t.cmd.Process.Pid {
		return true
	}
	for i := 0; i < 64 && parent > 1; i++ {
		if direct && parent != t.cmd.Process.Pid {
			return false
		}
		shell, next := processInfo(parent)
		program, _ := shell["path"].(string)
		switch filepath.Base(program) {
		case "sh", "bash", "dash", "ksh", "tcsh", "csh", "zsh", "fish", "nu":
		default:
			return false
		}
		if parent == t.cmd.Process.Pid {
			return true
		}
		parent = next
	}
	return false
}

// Antigravity keeps a presence file open for the active conversation.
// Only use handles from this foreground process. Other sessions can share
// its working directory, and old lock files remain on disk after exit.
func agyConversation(pid int, home string) string {
	root, err := filepath.EvalSymlinks(filepath.Join(home, ".gemini", "antigravity-cli"))
	if err != nil {
		return ""
	}
	presence := filepath.Join(root, "presence")
	var active string
	ambiguous := false
	ok := visitOpenPaths(pid, func(path string) {
		if filepath.Dir(path) != presence {
			return
		}
		id, lock := strings.CutSuffix(filepath.Base(path), ".lock")
		if !lock || !canonicalUUID.MatchString(id) {
			return
		}
		if active != "" && active != id {
			ambiguous = true
		}
		active = id
	})
	if !ok || ambiguous || active == "" {
		return ""
	}
	// Idle tabs close their database handles but retain the presence lock.
	// Confirm the conversation is saved without requiring an open database.
	info, err := os.Lstat(filepath.Join(root, "conversations", active+".db"))
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return active
}

// Detection is deliberately narrower than reporting. Only inspect the
// live foreground process and only read its command line after an explicit
// detection rule matches its actual executable.
func (t *Terminal) detectForeground() (object, uint64) {
	if t.lastExit != nil || !slices.ContainsFunc(t.trust, func(r trustRule) bool { return r.detect }) {
		return nil, 0
	}
	pid := t.foregroundPID()
	born := t.ownerBorn(pid)
	if born == 0 {
		return nil, 0
	}
	if seen := t.resumeSeen[pid]; seen.born == born && seen.at != 0 {
		return nil, 0
	}
	proc, parent := processInfo(pid)
	path, _ := proc["path"].(string)
	cwd, _ := proc["cwd"].(string)
	if path == "" || cwd == "" {
		return nil, 0
	}
	if !t.shellJob(pid, parent, true) {
		return nil, 0
	}
	var argv []string
	for _, rule := range t.trust {
		if !rule.detect || !sameProgram(path, rule.path) {
			continue
		}
		if argv == nil {
			argv = processArgv(pid)
			if len(argv) == 0 || slices.ContainsFunc(argv, func(v string) bool { return strings.Contains(v, t.secret) }) {
				return nil, 0
			}
		}
		candidate := argv
		if rule.program != nil && rule.program.Name == "agy" {
			id := agyConversation(pid, t.home)
			if id == "" {
				continue
			}
			candidate = []string{"agy", "--conversation", id}
		}
		if _, reason := rule.match(candidate, cwd); reason != "" {
			continue
		}
		if t.foregroundPID() != pid || t.ownerBorn(pid) != born {
			return nil, 0
		}
		return object{"owner": object{"pid": pid, "name": proc["name"]}, "source": "detected", "program": filepath.Base(candidate[0]), "command": candidate, "cwd": cwd}, born
	}
	return nil, 0
}

// Recheck on foreground changes, configuration reload and immediately
// before shutdown. Revoking detection removes that record immediately.
func (t *Terminal) refreshDetection() {
	next, born := t.detectForeground()
	i := slices.IndexFunc(t.resume, func(r object) bool { return r["source"] == "detected" })
	if i < 0 && next == nil {
		return
	}
	if i >= 0 {
		old := t.resume[i]
		if next != nil && old["owner"].(object)["pid"] == next["owner"].(object)["pid"] &&
			old["cwd"] == next["cwd"] && slices.Equal(originalCommand(old), next["command"].([]string)) &&
			t.resumeSeen[old["owner"].(object)["pid"].(int)].born == born {
			return
		}
		t.resume = slices.Delete(t.resume, i, i+1)
	}
	if next != nil {
		pid := next["owner"].(object)["pid"].(int)
		t.resumeSeen[pid] = resumeIdentity{born: born}
		next["reported_at"] = time.Now().UTC()
		t.resume = append([]object{next}, t.resume[:min(7, len(t.resume))]...)
	}
	t.resumeChanged("foreground")
}
