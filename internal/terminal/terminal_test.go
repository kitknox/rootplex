package terminal

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kitknox/rootplex/internal/setup"
)

func TestPaneBinDir(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(exe)
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("ROOTPLEX_BIN_DIR", "/stale")
	for _, tc := range []struct {
		name string
		args object
		want string
	}{
		{"inherited", object{}, dir + ":/usr/bin:/bin"},
		{"empty", object{"env": object{"PATH": nil}}, dir},
		{"explicit", object{
			"path_prepend": []string{"/custom/bin"},
			"env":          object{"PATH": "/bin:" + dir, "ROOTPLEX_BIN_DIR": "/override"},
		}, "/custom/bin:" + dir + ":/bin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.args["shell"] = "none"
			tc.args["command"] = []string{filepath.Base(exe)}
			cmd, _, err := command(Options{Args: tc.args})
			if err != nil {
				t.Fatal(err)
			}
			if cmd.Path != exe {
				t.Errorf("resolved %q, want %q", cmd.Path, exe)
			}
			for _, entry := range []string{"ROOTPLEX_BIN_DIR=" + dir, "PATH=" + tc.want} {
				if !slices.Contains(cmd.Env, entry) {
					t.Errorf("missing %q", entry)
				}
			}
		})
	}
}

func cat(t *testing.T, snapshot []byte) *Terminal {
	t.Helper()
	term, err := Start(Options{Args: object{"shell": "none", "command": []string{"/bin/cat"}}, Snapshot: snapshot})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(term.Close)
	return term
}

func call(t *testing.T, term *Terminal, name string, args object) object {
	t.Helper()
	r, err := term.Call(name, args)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return r
}

func await(t *testing.T, term *Terminal, text string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		got := call(t, term, "format", object{"trim": true})["content"].(string)
		if strings.Contains(got, text) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiting for %q, got %q", text, got)
		}
		time.Sleep(time.Millisecond * 20)
	}
}

func TestPTY(t *testing.T) {
	term := cat(t, nil)
	if mode := call(t, term, "input_mode", nil); mode["canonical"] != true {
		t.Fatal(mode)
	}
	if p := call(t, term, "process", nil); p["child"] == nil || p["foreground"] == nil {
		t.Fatal(p)
	}
	if err := term.Paste("paste\n"); err != nil {
		t.Fatal(err)
	}
	await(t, term, "paste")
	call(t, term, "key", object{"key": "unidentified", "text": "héllo"})
	call(t, term, "key", object{"key": "enter"})
	call(t, term, "write", object{"data": "world\r"})
	await(t, term, "héllo")
	await(t, term, "world")
	term.Close()
	if _, err := term.Snapshot(); err == nil {
		t.Fatal("snapshot after close")
	}
}

func feed(t *Terminal, data string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.feed([]byte(data))
}

func TestSnapshotStream(t *testing.T) {
	term := cat(t, nil)
	feed(term, "before\x1b[3")
	writes := make(chan []byte, 8)
	cancel, err := term.Subscribe(101, "owner", func(b []byte) { writes <- b })
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	feed(term, "1mafter")
	snap := <-writes
	if !bytes.HasPrefix(snap, []byte("GHOSTSNP")) {
		t.Fatalf("snapshot magic %.16x", snap)
	}
	if p := <-writes; !bytes.Contains(p, []byte("\x1b_rex1;101;")) {
		t.Fatalf("APC resize %q", p)
	}
	if p := <-writes; string(p) != "1mafter" {
		t.Fatalf("VT stream %q", p)
	}
	restored := cat(t, snap)
	feed(restored, "1mafter")
	await(t, restored, "beforeafter")
	if _, err := restored.Call("format", object{"format": "html"}); err != nil {
		t.Fatal(err)
	}
	if err := restored.Restore([]byte("bad")); err == nil {
		t.Fatal("invalid snapshot accepted")
	}
	await(t, restored, "beforeafter")
}

func TestOwnership(t *testing.T) {
	term := cat(t, nil)
	var messages [][]byte
	cancel, err := term.Subscribe(101, "", func(p []byte) { messages = append(messages, p) })
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if len(messages) != 2 || !bytes.Contains(messages[1], []byte(`"owner":null`)) {
		t.Fatal("expected snapshot and initial ownerless resize")
	}
	term.SetOwner("first")
	if _, err := term.CallFor("first", "resize", object{"columns": 80, "rows": 24}); err != nil {
		t.Fatal(err)
	}
	if _, err := term.CallFor("second", "resize", object{"columns": 126, "rows": 46}); err != nil {
		t.Fatal(err)
	}
	if r := call(t, term, "size", nil); r["columns"] != 80 {
		t.Fatal(r)
	}
	term.SetOwner("second")
	if r := call(t, term, "size", nil); r["columns"] != 126 || r["owner"] != "second" {
		t.Fatal(r)
	}
	term.Forget("second")
	if len(messages) != 4 || !bytes.Contains(messages[2], []byte(`"owner":"first"`)) || !bytes.Contains(messages[3], []byte(`"owner":"second"`)) {
		t.Error("expected resize acknowledgment and deferred resize on ownership transfer")
	}
	call(t, term, "set_theme", object{"foreground": "fffeff", "background": "#000000", "scheme": "dark", "palette": []any{"4=#ffaa12"}})
	if _, err := term.Call("resize", object{"rows": 42}); err == nil {
		t.Error("accepted missing columns")
	}
}

func TestRestoreCursor(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
	}{
		{"no saved cursor", "first\r\nsecond\r\nold prompt", "first\nsecond\nold prompt\nnew prompt"},
		{"stale saved cursor", "first\r\nsecond\x1b7\r\nold prompt", "first\nsecond\nold prompt\nnew prompt"},
		{"already on blank line", "first\r\nsecond\r\n", "first\nsecond\nnew prompt"},
		{"47 without saved cursor", "first\r\n\x1b[?47halt", "first\nnew prompt"},
		{"1047 stale cursor", "first\x1b7\r\nsecond\x1b[?1047h\x1b[Halt", "first\nsecond\nnew prompt"},
		{"47 empty primary", "\x1b[?47h\x1b[10;1Halt", "new prompt"},
		{"1047 full screen", strings.Repeat("line\r\n", 30) + "last\x1b[?1047h\x1b[Halt", strings.Repeat("line\n", 30) + "last\nnew prompt"},
		{"1049 saved cursor", "first\r\n\r\n\x1b[?1049h\x1b[Halt", "first\n\nnew prompt"},
		{"scrollback", strings.Repeat("line\r\n", 30) + "old prompt", strings.Repeat("line\n", 30) + "old prompt\nnew prompt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := cat(t, nil)
			feed(original, tc.input)
			snapshot, err := original.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			restored, err := Start(Options{Restore: true, Snapshot: snapshot, Args: object{"shell": "none", "command": []string{"/bin/cat"}}})
			if err != nil {
				t.Fatal(err)
			}
			defer restored.Close()
			feed(restored, "new prompt")
			if got := call(t, restored, "format", object{"trim": true})["content"]; got != tc.want {
				t.Fatalf("restored text = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRestoreFreshProcess(t *testing.T) {
	original := cat(t, nil)
	feed(original, "primary history\r\n\x1b[?1049h\x1b[?1002h\x1b[?1h\x1b[?25lold screen\x1b[3")
	snapshot, err := original.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	restored, err := Start(Options{Restore: true, Snapshot: snapshot, Args: object{"shell": "none", "command": []string{"/bin/cat"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	feed(restored, "1mnew output")
	if content := call(t, restored, "format", object{"trim": true})["content"]; content != "primary history\n1mnew output" {
		t.Fatalf("unexpected restored text %q", content)
	}
	restored.mu.Lock()
	defer restored.mu.Unlock()
	if restored.alternate() || restored.mode(1002) || restored.mode(1) || !restored.mode(25) {
		t.Fatal("new process inherited terminal modes")
	}
}

func TestClearEditedLine(t *testing.T) {
	for _, rows := range []int{1, 24} {
		term := cat(t, nil)
		call(t, term, "resize", object{"columns": 80, "rows": rows})
		feed(term, "history\r\nline to keep")
		if rows > 1 {
			feed(term, "\r\nold text below\x1b[A")
		}
		feed(term, "\r\x1b[4C")
		call(t, term, "clear", nil)
		feed(term, "!")
		if content := call(t, term, "format", object{"trim": true})["content"]; content != "line!to keep" {
			t.Fatalf("rows=%d, wrong cursor position or content %q", rows, content)
		}
		feed(term, "\x1b[?1049heditor")
		call(t, term, "clear", nil)
		await(t, term, "editor")
	}
}

func TestApplicationCursorEvent(t *testing.T) {
	term := &Terminal{size: geometry{80, 24, 8, 16}, input: make(chan []byte, 2)}
	if err := term.initVT(nil); err != nil {
		t.Fatal(err)
	}
	defer term.freeVT()
	for _, key := range []string{"\x1b[A", "\x1bOA"} {
		call(t, term, "event", object{"type": "key", "payload": object{"key": "arrow_up"}})
		select {
		case b := <-term.input:
			if string(b) != key {
				t.Errorf("got %q, expected %q", b, key)
			}
		default:
			t.Fatal("no encoded key")
		}
		feed(term, "\x1b[?1h")
	}
}

func TestProcessDescription(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "job.sh")
	if err := os.WriteFile(script, []byte("echo running\nread -r unused\n"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "mysh")
	shell := "/bin/bash"
	if _, err := os.Stat(shell); err != nil {
		shell = "/bin/sh"
	}
	if err := os.Symlink(shell, link); err != nil {
		t.Fatal(err)
	}
	term, err := Start(Options{Args: object{"shell": "none", "cwd": dir, "command": []string{link, "job.sh", "private-argument"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	await(t, term, "running")
	info := call(t, term, "process", nil)["child"].(object)
	if info["script"] != script || info["invoked_path"] != link || info["user"] == nil || strings.Contains(fmt.Sprint(info), "private-argument") {
		t.Fatalf("unexpected process fields: %v", info)
	}
	for _, argv := range [][]string{{"sh", "-c", script}, {"python3", "-m", script}, {"node", "-e", script}, {"python3", "missing", script}} {
		if got := scriptPath(dir, argv); got != "" {
			t.Errorf("misidentified a command argument as a script: %q", got)
		}
	}
}

func TestEffects(t *testing.T) {
	term := cat(t, nil)
	feed(term, "\x1b]2;build\a\x1b]7;file:///tmp\a\x1b]52;c;YWJj\a")
	if m := call(t, term, "title", nil); m["title"] != "build" {
		t.Error(m)
	}
	if m := call(t, term, "pwd", nil); m["pwd"] != "file:///tmp" {
		t.Error(m)
	}
	if m := call(t, term, "clipboard_read", nil); m["data"] != "abc" {
		t.Error(m)
	}
	feed(term, "\x1b]7501;state=blocked:kind=permission:app=terraform:msg=QXBwbHk/\a")
	records := call(t, term, "program_status", nil)["records"].([]object)
	if len(records) != 1 || records[0]["msg"] != "Apply?" {
		t.Error(records)
	}
	feed(term, "\x1b[?1049h")
	if m := call(t, term, "modes", nil); m["screen"] != "alternate" {
		t.Error(m)
	}
	call(t, term, "reset", nil)
	if records := call(t, term, "program_status", nil)["records"].([]object); len(records) != 0 {
		t.Error(records)
	}
}

func TestProgramResume(t *testing.T) {
	nonElevated(t)
	term := cat(t, nil)
	body := fmt.Sprintf("pid=%d:time=%d:argv=Y2F0", term.cmd.Process.Pid, time.Now().Unix())
	feed(term, fmt.Sprintf("\x1b]7577;%s:mac=%x\a", body, sha256.Sum256([]byte(body+":wrong"))))
	if r := call(t, term, "program_resume_records", nil)["records"].([]object); len(r) != 0 {
		t.Fatalf("unauthenticated record: %v", r)
	}
	feed(term, fmt.Sprintf("\x1b]7577;%s:mac=%x\a", body, sha256.Sum256([]byte(body+":"+term.secret))))
	if r := call(t, term, "program_resume_records", nil)["records"].([]object); len(r) != 1 || r[0]["program"] != "cat" || r[0]["trusted"] == true {
		t.Fatal(r)
	}
}

func TestPagedFormat(t *testing.T) {
	term := cat(t, nil)
	feed(term, "aa🙂bb")
	page := call(t, term, "format", object{"trim": true, "max_bytes": 4})
	if page["content"] != "aa" || page["id"] == nil {
		t.Fatal(page)
	}
	page = call(t, term, "blob_read", object{"id": page["id"], "offset": 2, "max_bytes": 4})
	if page["data"] != "🙂" {
		t.Fatal(page)
	}
}

func TestChildExit(t *testing.T) {
	ev := make(chan string, 32)
	term, err := Start(Options{Args: object{"shell": "/bin/sh", "login": false, "command": []string{"/bin/echo", "$HOME", "a;b"}}, Emit: func(name string, _ object) { ev <- name }})
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	timeout := time.After(3 * time.Second)
	sawExit := false
	for {
		select {
		case name := <-ev:
			if name == "child_exited" {
				sawExit = true
			}
			if name == "exit" {
				if !sawExit {
					t.Fatal("lifecycle event order")
				}
				await(t, term, "$HOME a;b")
				return
			}
		case <-timeout:
			t.Fatal("no exit event")
		}
	}
}

func TestTermOverride(t *testing.T) {
	t.Setenv("ROOTPLEX_TERM", "local-color")
	t.Setenv("HOME", t.TempDir())
	cmd, _, err := command(Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range cmd.Env {
		if value == "TERM=local-color" {
			return
		}
	}
	t.Error("terminal ignored ROOTPLEX_TERM")
}

func TestTermProgramPreference(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("TERM_PROGRAM", "ghostty")
	t.Setenv("ROOTPLEX_TERM", "local-color")
	check := func(want string) {
		t.Helper()
		cmd, _, err := command(Options{Args: object{"shell": "none", "command": []string{"/bin/sh"}}})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(cmd.Env, "TERM_PROGRAM="+want) || !slices.Contains(cmd.Env, "TERM=local-color") {
			t.Fatalf("expected TERM_PROGRAM=%s and unchanged TERM", want)
		}
	}
	check("rootplex")
	for _, name := range []string{"rex", "rootplex", "rex", "default"} {
		if err := setup.Run([]string{"terminfo", "program", name}); err != nil {
			t.Fatal(err)
		}
		if name == "default" {
			name = "rootplex"
		}
		check(name)
	}
	if err := setup.Run([]string{"terminfo", "program", "other"}); err == nil {
		t.Fatal("accepted unknown identity")
	}
	check("rootplex")
}

func TestThemeNotifications(t *testing.T) {
	x := &Terminal{size: geometry{80, 24, 8, 16}, input: make(chan []byte, 16), themes: map[string]theme{}}
	if err := x.initVT(nil); err != nil {
		t.Fatal(err)
	}
	defer x.freeVT()
	set := func(client, bg, fg, palette string) {
		t.Helper()
		if err := x.setTheme(client, object{"background": bg, "foreground": fg, "palette": []string{palette}}); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(want string) {
		t.Helper()
		var got string
		for len(x.input) > 0 {
			got += string(<-x.input)
		}
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	set("a", "101010", "cccccc", "1=#112233")
	expect("")
	x.SetOwner("a")
	x.feed([]byte("\033[?2031h"))
	set("a", "202020", "cccccc", "1=#112233")
	expect("\033[?997;1n")
	x.feed([]byte("\033]11;?\033\\\033[?2031$p"))
	expect("\033]11;rgb:2020/2020/2020\033\\\033[?2031;1$y")
	set("a", "#202020", "CCCCCC", "1=112233")
	expect("")
	set("a", "202020", "eeeeee", "1=#112233")
	expect("\033[?997;1n")
	set("a", "202020", "eeeeee", "1=#223344")
	expect("\033[?997;1n")
	set("b", "ffffff", "111111", "1=#223344")
	expect("")
	x.SetOwner("b")
	expect("\033[?997;2n")
	x.feed([]byte("\033[?2031l"))
	set("b", "101010", "cccccc", "1=#112233")
	expect("")
}

func TestAtomicInputAndFormatArea(t *testing.T) {
	term := cat(t, nil)
	feed(term, "abcdef\r\nghijkl")
	area := object{"from": object{"tag": "active", "x": 1, "y": 0}, "to": object{"tag": "active", "x": 3, "y": 1}, "rectangle": true}
	if got := call(t, term, "format", object{"area": area})["content"]; got != "bcd\nhij" {
		t.Fatalf("rectangle %q", got)
	}
	if got := call(t, term, "format", object{"area": object{"to": "cursor"}, "trim": true})["content"]; got != "abcdef\nghijkl" {
		t.Fatalf("cursor %q", got)
	}
	if _, err := term.Call("format", object{"area": object{"to": "unknown"}}); err == nil {
		t.Fatal("invalid endpoint")
	}
	feed(term, "\x1b[?2004h")
	term.mu.Lock()
	defer term.mu.Unlock()
	// Exercise the encoder with an isolated queue while holding the VT lock.
	term = &Terminal{vt: vt{term: term.term}, input: make(chan []byte, 4)}
	for _, invalid := range []object{{"text": "a", "paste": "b"}, {"key": "bogus"}, {}} {
		if _, err := term.inputParts(object{"parts": []any{object{"text": "before"}, invalid}}); err == nil || len(term.input) != 0 {
			t.Fatal("partial input", err)
		}
	}
	result, err := term.inputParts(object{"parts": []any{object{"text": "a"}, object{"paste": "b"}, object{"key": "enter"}}})
	want := "a\x1b[200~b\x1b[201~\r"
	if err != nil || result["bytes_written"] != len(want) || len(term.input) != 1 || string(<-term.input) != want {
		t.Fatal("atomic write", result, err)
	}
}
