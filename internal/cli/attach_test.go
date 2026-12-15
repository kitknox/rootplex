package cli

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	term "github.com/kitknox/rootplex/internal/terminal"
)

// The helper runs with a private controlling PTY, so attach opens /dev/tty
// just as it would when launched from an interactive shell.
func TestAttachHelper(t *testing.T) {
	socket := os.Getenv("GO_TEST_ATTACH_SOCKET")
	if socket == "" {
		return
	}
	if err := Run(socket, 5*time.Second, []string{"attach", os.Getenv("GO_TEST_ATTACH_SESSION")}); err != nil {
		t.Fatal(err)
	}
}

func TestInteractiveAttach(t *testing.T) {
	// Use a wrapper around cat for newly split panes too. This avoids running
	// shell startup files, ignores the login-shell -l flag on GNU cat, and
	// makes input destined for a given pane visible in the frame.
	shell := t.TempDir() + "/cat-shell"
	if err := os.WriteFile(shell, []byte("#!/bin/sh\nexec cat\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", shell)
	t.Setenv("HOME", t.TempDir())
	_, socket := startTestServer(t)
	c := client{endpoint: socket, timeout: 5 * time.Second}
	if err := c.connect(); err != nil {
		t.Fatal(err)
	}
	defer c.conn.CloseNow()
	block := M{"flavor": terminal + ".shell", "options": M{"initial_input": "before-attach\r"}}
	window := M{"window_label": "main", "layout": M{"block": block}}
	session, err := c.call("session.create", M{"label": "attach-fixture", "initial_windows": []M{window}})
	if err != nil {
		t.Fatal(err)
	}
	sid := str(session, "session_id")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exit := make(chan M, 1)
	outer, err := term.Start(term.Options{
		Args: M{
			"shell": "none", "command": []string{exe, "-test.run=^TestAttachHelper$"},
			"env": M{"GO_TEST_ATTACH_SOCKET": socket, "GO_TEST_ATTACH_SESSION": sid},
		},
		Emit: func(name string, p M) {
			if name == "child_exited" {
				exit <- p
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer outer.Close()
	call := func(method string, args M) M {
		t.Helper()
		out, err := outer.Call(method, args)
		if err != nil {
			t.Fatal(method, err)
		}
		return out
	}
	send := func(keys string) {
		t.Helper()
		call("write", M{"data": keys})
	}
	screen := func() string { return str(call("format", M{"trim": true}), "content") }
	await := func(want string) string {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			frame := screen()
			if strings.Contains(frame, want) {
				return frame
			}
			select {
			case e := <-exit:
				t.Fatalf("early exit %v waiting for %q\n%s", e, want, screen())
			default:
			}
			if time.Now().After(deadline) {
				t.Fatalf("waiting for %q\n%s", want, frame)
			}
			time.Sleep(15 * time.Millisecond)
		}
	}
	await("attach-fixture")
	await("before-attach")
	if m := call("modes", nil); m["screen"] != "alternate" {
		t.Fatal(m)
	}
	if m := call("input_mode", nil); m["canonical"] != false || m["echo"] != false {
		t.Fatal(m)
	}
	send("live-π\r")
	await("live-π")
	send("\x1b[200~paste-\x02d-safe\x1b[201~\r")
	await("-safe")
	send("\x02")
	await("d detach")
	send("%")
	await("│")
	checkPane := func(keys, word string, right bool) {
		t.Helper()
		send(keys + word + "\r")
		frame := await(word)
		for _, line := range strings.Split(frame, "\n") {
			left, other, ok := strings.Cut(line, "│")
			if ok && (right && strings.Contains(other, word) || !right && strings.Contains(left, word)) {
				return
			}
		}
		t.Fatalf("input went to the wrong pane, right=%v, text=%q\n%s", right, word, frame)
	}
	checkPane("", "split-right", true)
	checkPane("\x02\x1b[D", "focus-left", false)
	checkPane("\x1b[<0;72;4M\x1b[<0;72;4m", "mouse-right", true)
	// At 80 columns, a 50% vertical separator occupies column 41.
	send("\x1b[<0;41;5M\x1b[<32;31;5M\x1b[<0;31;5m")
	await("before-attach" + strings.Repeat(" ", 17) + "│")
	send("\x02c\x02,second\r")
	await("second*")
	send("other-window\r")
	await("other-window")
	send("\x02p")
	await("main*")
	await("mouse-right")
	// A captured drag near the top can generate repeated motion, wheel,
	// motion triples. None should displace the selected row.
	var history strings.Builder
	for i := range 60 {
		fmt.Fprintf(&history, "entry-%02d\r", i)
	}
	send(history.String() + "end-of-history\r")
	await("end-of-history")
	send("\x1b[<64;34;3M")
	topRight := func(frame string) string {
		row, _, _ := strings.Cut(frame, "\n")
		_, line, _ := strings.Cut(row, "│")
		return strings.TrimSpace(line)
	}
	selected := topRight(await("History  +3 "))
	if !strings.HasPrefix(selected, "entry-") {
		t.Fatalf("expected history, got %q", selected)
	}
	send("\x1b[<0;32;1M" + strings.Repeat("\x1b[<32;39;3M\x1b[<64;39;3M\x1b[<32;39;1M", 20))
	send("\x1b[<0;39;1m")
	if got := topRight(await("Ctrl-B ] to paste")); got != selected {
		t.Fatalf("wheel during a drag moved history from %q to %q", selected, got)
	}
	send("\x02]-pasted\r")
	await(selected + "-pasted")
	send("\x02d")
	select {
	case e := <-exit:
		if e["exit_code"] != 0 {
			t.Fatalf("attach exit %v\n%s", e, screen())
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("did not detach\n%s", screen())
	}
	if m := call("modes", nil); m["screen"] != "primary" {
		t.Fatal(m)
	}
	view, err := c.attach(sid)
	if err != nil || len(arr(view["windows"])) != 2 {
		t.Fatalf("detached session %v, %v", view, err)
	}
}
