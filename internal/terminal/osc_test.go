package terminal

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func nonElevated(t *testing.T) {
	t.Helper()
	if !resumeUser() {
		t.Skip("automatic resume is disabled for elevated users")
	}
}

func signedReport(term *Terminal, pid int, stamp int64, pairs string) string {
	body := fmt.Sprintf("pid=%d:time=%d:%s", pid, stamp, pairs)
	sum := sha256.Sum256([]byte(body + ":" + term.secret))
	return fmt.Sprintf("\x1b]7577;%s:mac=%x\x1b\\", body, sum)
}

func TestSimulatorDisplayHint(t *testing.T) {
	hints := make(chan any, 4)
	term, err := Start(Options{Args: object{"shell": "none", "command": []string{"/bin/cat"}}, Emit: func(name string, p object) {
		if name == "simulator_display" {
			hints <- p["aspect"]
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	for _, dims := range []string{"123;0", "-1;400", "100;200;300", "1200;2400"} {
		feed(term, "\x1b]9917;rootplex-simulator;"+dims+"\x1b\\")
	}
	select {
	case ratio := <-hints:
		if ratio != 0.5 {
			t.Fatal(ratio)
		}
	case <-time.After(time.Second):
		t.Fatal("missing display hint")
	}
}

func TestResumeAuthentication(t *testing.T) {
	t.Setenv("OSC7577_TOKEN", "inherited")
	term := cat(t, nil)
	second := cat(t, nil)
	if !resumeUser() {
		if term.secret != "" || second.secret != "" {
			t.Fatal("resume token for elevated user")
		}
		return
	}
	if len(term.secret) < 22 || len(term.secret) > 64 || term.secret == "inherited" || term.secret == second.secret {
		t.Fatal("invalid per-terminal token")
	}
	pid, now := term.cmd.Process.Pid, time.Now().Unix()
	report := func(stamp int64, pairs string) { feed(term, signedReport(term, pid, stamp, pairs)) }
	records := func() []object { return call(t, term, "program_resume_records", nil)["records"].([]object) }
	report(now, "argv=Y2F0,,ZQ:need=argv,time:future=end")
	r := records()
	if len(r) != 1 || !reflect.DeepEqual(r[0]["command"], []string{"cat", "", "e"}) {
		t.Fatal("valid unpadded argv rejected")
	}
	for _, p := range []string{
		signedReport(term, pid, now-1, "clear=1"), signedReport(term, pid, now+120, "clear=1"),
		signedReport(second, pid, now, "clear=1"), signedReport(term, second.cmd.Process.Pid, now, "argv=Y2F0"),
		"\x1b]7577;?\x07", "\x1b[?1049h\x1b[?1049l\x1b]133;A\x07\x1bc",
	} {
		feed(term, p)
		if !reflect.DeepEqual(records(), r) {
			t.Fatal("invalid or unrelated sequence modified existing record")
		}
	}
	for _, invalid := range []string{
		"argv=Y2F0:need=future", "argv=Y2F0:need=argv,", "argv=Y2F0:argv=Y2F0",
		"clear=0", "argv=Y2F0:clear=1", "argv=Li9jYXQ=", "argv=Y2F0:cwd=Lg==", "argv=Y2F0,Cg==", "argv=Y2F0,/w==",
		"argv=Y2F0," + base64.StdEncoding.EncodeToString([]byte(term.secret)),
	} {
		report(now, "argv=Y2F0")
		if len(records()) != 1 {
			t.Fatal("valid record rejected")
		}
		report(now, invalid)
		if len(records()) != 0 {
			t.Fatal("authenticated invalid report retained old record")
		}
	}
	report(now, "argv=Y2F0")
	report(now, "clear=1")
	report(now-1, "argv=Y2F0")
	if len(records()) != 0 {
		t.Fatal("older report replayed after clear")
	}
}

func TestResumeAllowlistedFlags(t *testing.T) {
	nonElevated(t)
	t.Setenv("PATH", "/bin")
	root := t.TempDir()
	term := cat(t, nil)
	rule := object{"name": "cat", "cwd": root, "path": "/bin/cat", "bare": true,
		"flags": object{"-u": true, "--profile": []any{"work", "personal"}}}
	term.SetTrust([]object{rule})
	for _, args := range [][]string{{"cat", "-u"}, {"cat", "--profile", "work"}, {"/bin/cat", "--profile=personal", "-u"}} {
		reportCommand(term, root, args...)
		launch := term.ResumeOptions()
		if !reflect.DeepEqual(launch["command"], args) {
			t.Fatal("argument boundaries changed")
		}
		if e := ValidateResume(launch, []object{rule}); e != nil {
			t.Fatal(e)
		}
	}
	for _, args := range [][]string{{"cat", "-u", "-u"}, {"cat", "--profile=unknown"}, {"cat", "--profile"}, {"cat", "-u=1"}, {"cat", "--extra"}, {"cat", "--profile", "-u"}, {"cat", "extra"}} {
		reportCommand(term, root, args...)
		if term.ResumeOptions() != nil {
			t.Fatal("unexpected flag or value accepted", args)
		}
	}
	reportCommand(term, root, "cat", "-u")
	pid := term.cmd.Process.Pid
	term.mu.Lock()
	seen := term.resumeSeen[pid]
	seen.born++
	term.resumeSeen[pid] = seen
	term.mu.Unlock()
	if term.ResumeOptions() != nil {
		t.Fatal("changed process start time accepted")
	}
}

func TestResumeEventsRedactAndReset(t *testing.T) {
	nonElevated(t)
	events := make(chan object, 4)
	term, err := Start(Options{Args: object{"shell": "none", "command": []string{"/bin/cat"}}, Emit: func(name string, m object) {
		if name == "program_resume_changed" {
			events <- m
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	root := t.TempDir()
	reportCommand(term, root, "cat", "example-private-argument")
	select {
	case m := <-events:
		if strings.Contains(fmt.Sprint(m), "example-private") || strings.Contains(fmt.Sprint(m), "command") {
			t.Fatal("event exposed command")
		}
	case <-time.After(time.Second):
		t.Fatal("missing event")
	}
	feed(term, "history\r\n\x1b[?1049h\x1b[?25l\x1b[?1003h\x1b[?2004h")
	snap, err := term.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	rules := []object{{"name": "cat", "cwd": root, "path": "/bin/cat"}}
	term.SetTrust(rules)
	reportCommand(term, root, "/bin/cat")
	resumed, err := Start(Options{Resume: true, Snapshot: snap, Trust: rules, Args: term.ResumeOptions()})
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Close()
	resumed.mu.Lock()
	modeWrong := resumed.alternate() || resumed.mode(1003) || resumed.mode(2004) || !resumed.mode(25)
	resumed.mu.Unlock()
	if modeWrong {
		t.Error("restored old input or alternate modes")
	}
	await(t, resumed, "history")
}

func TestStatusHierarchyAndLifecycle(t *testing.T) {
	term := cat(t, nil)
	write := func(payload string) { feed(term, "\x1b]7501;"+payload+"\x1b\\") }
	records := func() []object { return call(t, term, "program_status", nil)["records"].([]object) }
	write("state=idle:app=builder")
	write("state=working:id=compile:progress=10")
	write("state=done:id=compile/unit")
	write("state=error:id=lint")
	if r := records(); len(r) != 4 || r[2]["effective_app"] != "builder" || r[1]["progress"] != 10 {
		t.Fatal(r)
	}
	write("state=working:id=lint:msg=Cg==")
	if r := records(); r[3]["state"] != "error" {
		t.Fatal("invalid text replaced status")
	}
	feed(term, "\x1b]133;A\x07")
	if r := records(); len(r) != 3 || r[0]["state"] != "idle" || r[1]["state"] != "done" || r[1]["effective_app"] != "builder" || r[2]["state"] != "error" {
		t.Fatal(r)
	}
	write("state=clear:id=compile")
	if r := records(); len(r) != 2 || r[1]["id"] != "lint" {
		t.Fatal(r)
	}
	write("state=clear")
	if len(records()) != 0 {
		t.Fatal("status survived clear")
	}
}

func TestResumeIgnoresInheritedToken(t *testing.T) {
	t.Setenv("OSC7577_TOKEN", "old")
	cmd, _, err := command(Options{Args: object{"env": object{"OSC7577_TOKEN": "override"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range cmd.Env {
		if strings.HasPrefix(pair, "OSC7577_TOKEN=") {
			t.Fatal("inherited an old token")
		}
	}
	if !resumeUser() && os.Geteuid() == 0 && ValidateResume(object{}, nil) == nil {
		t.Fatal("root resumed")
	}
}
