package terminal

import (
	"fmt"
	"maps"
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
