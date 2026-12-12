//go:build integration

package e2e

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestUseServer(t *testing.T) {
	f := setup(t)
	state := filepath.Join(f.dir, "state")
	if runtime.GOOS == "darwin" {
		state = filepath.Join(f.dir, "Library", "Application Support")
	}
	alternate := filepath.Join(state, "rex", "server.sock")
	local := filepath.Join(state, "rootplex", "server.sock")
	link := func(path, socket string) {
		t.Helper()
		check(t, os.MkdirAll(filepath.Dir(path), 0700))
		check(t, os.Symlink(socket, path))
	}
	// Each invocation starts a new process with the same private home.
	run := func(want string, args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		out, err := f.cmd(ctx, args...).CombinedOutput()
		if err != nil || !strings.Contains(string(out), want) {
			t.Fatalf("%v: %v, got %q, want %q", args, err, out, want)
		}
	}

	link(alternate, f.socket)
	f.call("session.create", obj{"label": "alternate-only"})
	run("", "use", "rex")
	run(alternate, "use")
	run("alternate-only", "ls", "--json")
	run(f.socket, "server", "status")
	if _, err := os.Lstat(local); !os.IsNotExist(err) {
		t.Fatalf("unexpected local server socket after selecting another server: %v", err)
	}

	other := setup(t)
	link(local, other.socket)
	other.call("session.create", obj{"label": "local-only"})
	run("local-only", "-S", "rootplex", "ls", "--json")
	run("alternate-only", "ls", "--json")
	run("", "use", "rootplex")
	run("alternate-only", "-S", "rex", "ls", "--json")
	run("local-only", "ls", "--json")

	f.stop()
	run("", "use", "rex")
	run(alternate, "use")
	// A missing socket must never redirect a request to the live local one.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if out, err := f.cmd(ctx, "ls").CombinedOutput(); err == nil || !strings.Contains(string(out), alternate) {
		t.Fatalf("expected a connection error for %s, got %v %s", alternate, err, out)
	}
	cmd := f.cmd(ctx, "ls", "--json")
	cmd.Env = append(cmd.Env, "ROOTPLEX_SERVER=rootplex")
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "local-only") {
		t.Fatalf("environment override failed: %v %s", err, out)
	}
	other.stop()
	run("", "use", "default")
	run(local, "use")
}
