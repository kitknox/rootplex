package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kitknox/rootplex/internal/cli"
	"github.com/kitknox/rootplex/internal/server"
)

func TestGlobalForwardFlags(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "rp-flags-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s")
	t.Setenv("HOME", dir)
	t.Setenv("ROOTPLEX_SERVER", socket)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready := make(chan struct{})
	stopped := make(chan error, 1)
	go func() {
		stopped <- server.Run(ctx, server.Config{Dir: dir, Endpoints: []string{socket}, SocketMode: 0600, Ready: func() error { close(ready); return nil }})
	}()
	select {
	case <-ready:
	case err := <-stopped:
		if errors.Is(err, syscall.EPERM) {
			t.Skip("sandbox prohibits sockets")
		}
		t.Fatal(err)
	}
	defer func() {
		cancel()
		if err := <-stopped; err != nil {
			t.Error(err)
		}
	}()
	if _, err := cli.AdminCall(socket, "", "", time.Second, "session.create", cli.M{"label": "-v"}); err != nil {
		t.Fatal(err)
	}
	file, err := os.CreateTemp(dir, "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	orig := os.Stderr
	os.Stderr = file
	defer func() { os.Stderr = orig }()
	path, target := filepath.Join(dir, "listener"), filepath.Join(dir, "target")
	exited := make(chan error, 1)
	go func() { exited <- run([]string{"--verbose", "forward", "new", "-s", "-v", "-R", path + ":" + target}) }()
	for end := time.Now().Add(3 * time.Second); ; {
		select {
		case err := <-exited:
			t.Fatalf("unexpected early exit: %v", err)
		default:
		}
		data, err := os.ReadFile(file.Name())
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), path+" -> "+target) {
			break
		}
		if time.Now().After(end) {
			t.Fatal("missing verbose forward address")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := run([]string{"kill", "--", "-v"}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		if err != cli.ExitError(3) {
			t.Fatalf("session destruction status: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("forward did not exit")
	}
}

func TestGlobalFlagValidation(t *testing.T) {
	for _, args := range [][]string{{"--color", "sometimes", "version"}, {"--verbose=on", "version"}} {
		if err := run(args); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}
