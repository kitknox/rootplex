package terminal

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDetectForeground(t *testing.T) {
	nonElevated(t)
	dir := t.TempDir()
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	events := make(chan object, 16)
	term, err := Start(Options{Args: object{"shell": "none", "command": []string{"/bin/cat", "-u"}, "cwd": root}, Emit: func(name string, ev object) {
		if name == "program_resume_changed" {
			events <- ev
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	rule := object{"name": "viewer", "path": "/bin/cat", "cwd": root, "args": []any{"-u"}}
	term.SetTrust([]object{rule})
	if next := term.ResumeOptions(); next != nil {
		t.Fatal("detected without opt-in")
	}
	detect := maps.Clone(rule)
	detect["detect"] = true
	term.SetTrust([]object{detect})
	next := term.ResumeOptions()
	if next == nil || next["source"] != "detected" || !slices.Equal(next["command"].([]string), []string{"/bin/cat", "-u"}) || next["cwd"] != root {
		t.Fatalf("foreground detection failed: pid=%d foreground=%d argv count=%d", term.cmd.Process.Pid, term.foregroundPID(), len(processArgv(term.cmd.Process.Pid)))
	}
	rec := call(t, term, "program_resume_records", nil)["records"].([]object)
	if len(rec) != 1 || rec[0]["source"] != "detected" || rec[0]["chosen"] != true || rec[0]["trusted"] != true {
		t.Fatal("invalid detection record")
	}
	select {
	case ev := <-events:
		if strings.Contains(fmt.Sprint(ev), "-u") || strings.Contains(fmt.Sprint(ev), "command") {
			t.Fatal("event contained command arguments")
		}
	case <-time.After(time.Second):
		t.Fatal("missing detection notification")
	}
	if err := ValidateResume(next, []object{rule}); err == nil {
		t.Fatal("detected command allowed after detecting rule removed")
	}
	if err := ValidateResume(next, []object{detect}); err != nil {
		t.Fatal(err)
	}
	restored, err := Start(Options{Resume: true, Trust: []object{detect}, Args: next})
	if err != nil {
		t.Fatal(err)
	}
	restored.Close()
	term.SetTrust([]object{rule})
	if term.ResumeOptions() != nil || len(call(t, term, "program_resume_records", nil)["records"].([]object)) != 0 {
		t.Fatal("revoked detection still active")
	}
	for key, wrong := range (object{"cwd": t.TempDir(), "path": "/bin/echo", "args": []any{}, "detect": "yes"}) {
		bad := maps.Clone(detect)
		bad[key] = wrong
		term.SetTrust([]object{bad})
		if term.ResumeOptions() != nil {
			t.Fatal("permitted mismatch", key)
		}
	}
	term.SetTrust([]object{detect})
	reportCommand(term, root, "/bin/cat", "-u")
	next = term.ResumeOptions()
	if next == nil || next["source"] != nil {
		t.Fatal("explicit report did not replace detected command")
	}
	feed(term, signedReport(term, term.cmd.Process.Pid, time.Now().Unix(), "clear=1"))
	if term.ResumeOptions() != nil {
		t.Fatal("detection undid authenticated withdrawal")
	}
}

func TestSplitArgv(t *testing.T) {
	if v := splitArgv([]byte("name\x00\x00two words\x00")); !slices.Equal(v, []string{"name", "", "two words"}) {
		t.Fatal(v)
	}
	for _, bad := range []string{"", "app", "\x00", "app\x00bad\n\x00"} {
		if splitArgv([]byte(bad)) != nil {
			t.Fatal("malformed command accepted")
		}
	}
}

func TestAntigravityDetection(t *testing.T) {
	nonElevated(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", home)
	exe := filepath.Join(home, "agy")
	if err := os.Symlink("/bin/cat", exe); err != nil {
		t.Fatal(err)
	}
	rule := object{"name": "agy", "path": exe, "cwd": home, "program": &ProgramPolicy{Name: "agy"}, "bare": true, "detect": true, "args": []any{"--conversation", object{"match": "uuid"}}}
	id := "01234567-89ab-cdef-0123-456789abcdef"
	other := "11111111-89ab-cdef-0123-456789abcdef"
	dir := filepath.Join(home, ".gemini", "antigravity-cli")
	lock, db := "presence/"+id+".lock", "conversations/"+id+".db"
	second := "presence/" + other + ".lock"
	for _, path := range []string{lock, db, second, "presence/invalid.lock"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, path), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	start := func(t *testing.T, files ...string) *Terminal {
		t.Helper()
		// Carry the fixture descriptors across exec, leaving cat on the PTY.
		script := "exec /bin/cat"
		for i, path := range files {
			script += fmt.Sprintf(" %d<%s", 3+i, path)
		}
		term, err := Start(Options{Args: object{"cwd": dir, "shell": "none", "command": []string{"/bin/sh", "-c", script}}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(term.Close)
		for deadline := time.Now().Add(time.Second); !sameProgram(executablePath(term.cmd.Process.Pid), exe); {
			if time.Now().After(deadline) {
				t.Fatal("fixture failed to exec")
			}
			time.Sleep(10 * time.Millisecond)
		}
		return term
	}
	for _, tc := range []struct {
		name  string
		files []string
		want  bool
	}{
		{"active", []string{lock, db}, true},
		{"idle", []string{lock}, true},
		{"stale lock", []string{db}, false},
		{"missing database", []string{second, db}, false},
		{"ambiguous", []string{lock, db, second}, false},
		{"invalid", []string{"presence/invalid.lock", db}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			term := start(t, tc.files...)
			rules := []object{rule}
			term.SetTrust(rules)
			launch := term.ResumeOptions()
			if !tc.want {
				if launch != nil {
					t.Fatal("unexpected launch", launch)
				}
				return
			}
			if launch == nil || launch["source"] != "detected" || !slices.Equal(launch["command"].([]string), []string{"agy", "--conversation", id}) || ValidateResume(launch, rules) != nil {
				t.Fatal("missing conversation", launch)
			}
			disabled := maps.Clone(rule)
			disabled["detect"] = false
			term.SetTrust([]object{disabled})
			if term.ResumeOptions() != nil || ValidateResume(launch, []object{disabled}) == nil {
				t.Fatal("detection survived opt-out")
			}
		})
	}

	t.Run("two idle panes", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(dir, "conversations", other+".db"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		firstPane := start(t, lock)
		secondPane := start(t, second)
		rules := []object{rule}
		firstPane.SetTrust(rules)
		secondPane.SetTrust(rules)
		for pane, want := range map[*Terminal]string{firstPane: id, secondPane: other} {
			launch := pane.ResumeOptions()
			if launch == nil || !slices.Equal(launch["command"].([]string), []string{"agy", "--conversation", want}) || ValidateResume(launch, rules) != nil {
				t.Fatalf("expected conversation %s, got %v", want, launch)
			}
		}
	})
}
