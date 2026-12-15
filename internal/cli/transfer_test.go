package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kitknox/rootplex/internal/server"
)

func TestParseForward(t *testing.T) {
	for _, in := range []string{"0:db:5432", "*:22:localhost:22", "[::1]:1234:[fe80::1]:55", "~/a:/tmp/b", "./listen:host:80", "127.0.0.1:0:/tmp/proxy"} {
		if _, err := parseForward(in, false); err != nil {
			t.Errorf("%s: %v", in, err)
		}
	}
	for _, in := range []string{"", ":", "host:port", "1234:host:0", "-1:host:80", "localhost:80:host:80", "0:host:65536"} {
		if _, err := parseForward(in, false); err == nil {
			t.Errorf("accepted %q", in)
		}
	}
}

func TestForwardOpenByFullBlockID(t *testing.T) {
	_, socket := startTestServer(t)
	if err := Run(socket, 3*time.Second, []string{"forward", "open", "--url-only", "block:01a26aea-9841-7fb6-b238-3b7bbb703c6c"}); err == nil || !strings.Contains(err.Error(), "block ") {
		t.Fatalf("expected a failed block lookup, got %v", err)
	}
}

func TestCopyLiteralLocalFiles(t *testing.T) {
	dir, socket := startTestServer(t)
	run := func(args ...string) {
		t.Helper()
		if err := Run(socket, 3*time.Second, args); err != nil {
			t.Fatal(err)
		}
	}
	run("api", "call", "session.create", `{"label":"demo"}`)
	run("hosts", "add", "test", socket)
	from := filepath.Join(dir, "report[2].txt")
	for path, text := range map[string]string{from: "requested", filepath.Join(dir, "report2.txt"): "wrong"} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	to := filepath.Join(dir, "remote")
	run("cp", "-s", "demo", from, "test:"+to)
	if got, err := os.ReadFile(to); err != nil || string(got) != "requested" {
		t.Fatal(string(got), err)
	}
	out := filepath.Join(dir, "out")
	run("cp", "-s", "demo", ":"+filepath.Join(dir, "report[2].txt"), out)
	if got, err := os.ReadFile(out); err != nil || string(got) != "wrong" {
		t.Fatal("remote pattern did not expand", string(got), err)
	}
	run("hosts", "add", "offline", filepath.Join(dir, "missing"))
	for _, args := range [][]string{{"--host-label", "offline", "--account", "builder", "ls"}, {"--account", "builder", "cp", "offline:x", "."}} {
		if err := Run(socket, time.Second, args); err == nil || !strings.Contains(err.Error(), "offline") {
			t.Fatalf("directory unexpectedly received account: %v", err)
		}
	}
}

func TestReclaimForward(t *testing.T) {
	dir, socket := startTestServer(t)
	connect := func() *client {
		c := &client{endpoint: socket, timeout: 3 * time.Second}
		if err := c.connect(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.conn.CloseNow() })
		return c
	}
	first := connect()
	s, err := first.call("session.create", M{"label": "forward"})
	if err != nil {
		t.Fatal(err)
	}
	sid := str(s, "session_id")
	if _, err = first.attach(sid); err != nil {
		t.Fatal(err)
	}
	opts := M{"path": filepath.Join(dir, "listener"), "client_target": filepath.Join(dir, "target")}
	id, err := first.forwardID(sid, "listen", opts)
	if err != nil {
		t.Fatal(err)
	}
	first.conn.CloseNow()
	next := connect()
	if _, err = next.attach(sid); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(time.Second); ; {
		resp, err := next.call("session.list_blocks", M{"session_id": sid})
		if err != nil {
			t.Fatal(err)
		}
		blocks := arr(resp["blocks"])
		if len(blocks) == 1 && str(obj(blocks[0]), "owner") == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("forward not released: %v", resp)
		}
		time.Sleep(time.Millisecond)
	}
	if got, err := next.forwardID(sid, "listen", opts); err != nil || got != id {
		t.Fatalf("reclaim got %q, want %q: %v", got, id, err)
	}
	other := connect()
	if _, err = other.attach(sid); err != nil {
		t.Fatal(err)
	}
	if _, err = other.forwardID(sid, "listen", opts); err == nil {
		t.Fatal("took over an active listener")
	}
}

func startTestServer(t *testing.T) (string, string) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "rp-cli-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "server.sock")
	ctx, cancel := context.WithCancel(t.Context())
	exit := make(chan error, 1)
	go func() {
		exit <- server.Run(ctx, server.Config{Endpoints: []string{socket}, Dir: dir, SocketMode: 0600})
	}()
	t.Cleanup(cancel)
	for range 300 {
		select {
		case err := <-exit:
			if errors.Is(err, syscall.EPERM) {
				t.Skip("sandbox prohibits Unix sockets")
			}
			t.Fatal(err)
		default:
		}
		if _, err := os.Stat(socket); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-exit:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(3 * time.Second):
			t.Error("shutdown timeout")
		}
	})
	return dir, socket
}

func TestCopyAndForward(t *testing.T) {
	dir, socket := startTestServer(t)
	run := func(args ...string) {
		t.Helper()
		if err := Run(socket, 3*time.Second, args); err != nil {
			t.Fatal(err)
		}
	}
	run("api", "call", "session.create", `{"label":"transfer"}`)
	from := filepath.Join(dir, "in")
	remote := ":" + filepath.Join(dir, "there")
	to := filepath.Join(dir, "out")
	content := bytes.Repeat([]byte("sample"), 40000)
	if err := os.WriteFile(from, content, 0600); err != nil {
		t.Fatal(err)
	}
	run("cp", "-s", "transfer", from, remote)
	run("cp", "-s", "transfer", remote, to)
	if got, err := os.ReadFile(to); err != nil || !bytes.Equal(content, got) {
		t.Fatalf("copy mismatch: %v", err)
	}

	end := filepath.Join(dir, "echo.sock")
	ln, err := net.Listen("unix", end)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer conn.Close(); io.Copy(conn, conn) }()
		}
	}()
	left, right := filepath.Join(dir, "local.sock"), filepath.Join(dir, "remote.sock")
	done := make(chan error, 1)
	go func() {
		done <- Run(socket, 3*time.Second, []string{"forward", "new", "-s", "transfer", "-L", left + ":" + end, "-R", right + ":" + end, "-v"})
	}()
	for range 300 {
		select {
		case err := <-done:
			t.Fatalf("early exit: %v", err)
		default:
		}
		if _, err := os.Stat(right); err == nil {
			break
		}
		time.Sleep(time.Millisecond * 10)
	}
	defer func() {
		run("forward", "close", "--all", "-s", "transfer")
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(3 * time.Second):
			t.Error("forwards did not stop")
		}
	}()
	for _, addr := range []string{left, right} {
		conn, err := net.DialTimeout("unix", addr, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		conn.SetDeadline(time.Now().Add(3 * time.Second))
		if _, err := conn.Write([]byte("hello")); err != nil {
			t.Fatal(err)
		}
		conn.(*net.UnixConn).CloseWrite()
		got, err := io.ReadAll(conn)
		conn.Close()
		if err != nil || string(got) != "hello" {
			t.Errorf("relay via %s: %q %v", addr, got, err)
		}
	}
}
