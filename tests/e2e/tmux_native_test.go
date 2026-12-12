//go:build integration && tmux

package e2e

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rootplex/internal/terminal"
)

// Use an independent PTY for the official client. The session comes from
// the control API, so a second daemon or a local echo cannot satisfy this test.
func TestTmuxNativeAttach(t *testing.T) {
	bin := os.Getenv("ROOTPLEX_TEST_TMUX")
	if bin == "" {
		var err error
		bin, err = exec.LookPath("tmux")
		if err != nil {
			t.Skip("install tmux or set ROOTPLEX_TEST_TMUX")
		}
	}
	bin, err := filepath.Abs(bin)
	check(t, err)
	dir, err := os.MkdirTemp("/tmp", "rp-native-")
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := dir + "/tmux.sock"
	f := setupWith(t, "--tmux-socket", sock, "--restore=false")
	// -N prevents starting a fallback tmux server if the listener is down.
	client := []string{bin, "-N", "-S", sock}
	native := func(args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, append(client[1:], args...)...)
		cmd.Dir = dir
		cmd.Env = []string{"HOME=" + dir, "TERM=xterm", "SHELL=/bin/sh", "PATH=/usr/bin:/bin"}
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v: %v\n%s", args, err, b)
		}
		return strings.TrimSpace(string(b))
	}

	s := f.call("session.create", obj{"label": "native", "initial_windows": []obj{{"window_label": "main", "layout": leaf}}})
	sid := s["session_id"].(string)
	bid := s["initial_windows"].([]any)[0].(obj)["block_ids"].([]any)[0].(string)
	f.call("session.attach", obj{"session_id": sid})
	pane := func(method string, args obj) obj {
		t.Helper()
		return f.call(term+"."+method, obj{"session_id": sid, "block_id": bid, "args": args})
	}
	pane("write", obj{"data": "before-attach\r"})
	first := native("list-panes", "-t", "native:", "-F", "#{pane_id}")
	if !strings.HasPrefix(first, "%") {
		t.Fatalf("expected one pane, got %q", first)
	}

	t.Setenv("HOME", dir)
	t.Setenv("ROOTPLEX_TERM", "xterm")
	exit := make(chan obj, 1)
	outer, err := terminal.Start(terminal.Options{
		Args: obj{"shell": "none", "command": append(client, "attach-session", "-t", "native")},
		Emit: func(name string, p obj) {
			if name == "child_exited" {
				exit <- p
			}
		},
	})
	check(t, err)
	defer outer.Close()
	call := func(method string, args obj) obj {
		t.Helper()
		out, err := outer.Call(method, args)
		check(t, err)
		return out
	}
	send := func(keys string) { call("write", obj{"data": keys}) }
	screen := func() string { return call("format", obj{"trim": true})["content"].(string) }
	await := func(want string) {
		t.Helper()
		until := time.Now().Add(5 * time.Second)
		for !strings.Contains(screen(), want) {
			select {
			case e := <-exit:
				t.Fatalf("early exit %v waiting for %q\n%s", e, want, screen())
			case <-time.After(15 * time.Millisecond):
			}
			if time.Now().After(until) {
				t.Fatalf("waiting for %q\n%s", want, screen())
			}
		}
	}
	await("before-attach")
	if m := call("modes", nil); m["screen"] != "alternate" {
		t.Fatalf("expected alternate screen, got %v", m)
	}
	if m := call("input_mode", nil); m["canonical"] != false || m["echo"] != false {
		t.Fatalf("expected raw input, got %v", m)
	}
	send("typed-π\r")
	await("typed-π")
	if text := pane("format", obj{"trim": true})["content"].(string); !strings.Contains(text, "typed-π") {
		t.Fatalf("client input missing from original terminal\n%s", text)
	}
	call("resize", obj{"columns": 120, "rows": 31})
	until := time.Now().Add(5 * time.Second)
	for {
		size := pane("size", obj{})
		if size["columns"] == float64(120) && size["rows"] == float64(30) {
			break // The remaining row belongs to the status line.
		}
		if time.Now().After(until) {
			t.Fatalf("client resize did not reach pane: %v", size)
		}
		time.Sleep(15 * time.Millisecond)
	}
	if size := native("list-clients", "-t", "native", "-F", "#{client_width}x#{client_height}"); size != "120x31" {
		t.Fatalf("registered tmux client size = %q", size)
	}

	// Independent native commands must update the attached client's layout.
	native("rename-window", "-t", "native:0", "renamed")
	await("renamed*")
	second := native("split-window", "-h", "-t", first, "-P", "-F", "#{pane_id}", "/bin/cat")
	await("│")
	if ids := native("list-panes", "-t", "native:", "-F", "#{pane_id}"); ids != first+"\n"+second || first == second {
		t.Fatalf("pane IDs changed after split: %q", ids)
	}
	send("new-pane\r")
	await("new-pane")
	if text := native("capture-pane", "-p", "-t", second); !strings.Contains(text, "new-pane") {
		t.Fatalf("input missing from split pane\n%s", text)
	}
	native("new-session", "-d", "-s", "alternate", "-n", "switched", "/bin/cat")
	native("switch-client", "-t", "=alternate")
	await("switched*")
	send("in-alternate\r")
	await("in-alternate")
	if text := native("capture-pane", "-p", "-t", "alternate:"); !strings.Contains(text, "in-alternate") {
		t.Fatalf("input did not follow the active client\n%s", text)
	}
	native("switch-client", "-t", "=native")
	await("renamed*")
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
		t.Fatalf("screen was not restored: %v", m)
	}
	native("has-session", "-t", "native")
	if clients := native("list-clients", "-t", "native", "-F", "#{client_pid}"); clients != "" {
		t.Fatalf("stale registration after detach: %q", clients)
	}
	if text := native("capture-pane", "-p", "-t", first); !strings.Contains(text, "typed-π") {
		t.Fatalf("original pane did not survive detach\n%s", text)
	}
	f.cli("server", "stop")
	select {
	case e := <-f.done:
		f.proc = nil
		check(t, e)
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop")
	}
	if _, err := os.Lstat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket cleanup after stop: %v", err)
	}
}
