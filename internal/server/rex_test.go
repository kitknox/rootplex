package server

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestLiveRexMode(t *testing.T) {
	dir := t.TempDir()
	sock, stop := startTest(t, dir)
	defer stop()
	main := newWire(t, sock, "")
	status := main.call("server.rex", M{})
	path := str(status, "socket")
	if flag(status, "enabled") || flag(status, "active") || path != filepath.Join(dir, "rex.sock") {
		t.Fatal(status)
	}
	for range 2 {
		status = main.call("server.rex", M{"enabled": true, "local_only": true})
		if !flag(status, "active") || !flag(status, "enabled") {
			t.Fatal(status)
		}
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	rex := newWire(t, path, "")
	before := main.call("server.status", M{})
	if len(arr(before["listeners"])) != 2 {
		t.Fatal(before)
	}
	for range 2 {
		status = rex.call("server.rex", M{"enabled": false})
		if flag(status, "active") || flag(status, "enabled") {
			t.Fatal(status)
		}
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("Rex socket still present: %v", err)
	}
	for _, c := range []*testWire{main, rex} {
		after := c.call("server.status", M{})
		if after["instance_id"] != before["instance_id"] || len(arr(after["listeners"])) != 1 {
			t.Fatal(after)
		}
	}
}

func TestRexRestoreConflictAndRetry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rex.sock")
	run := func(check func(*testWire)) {
		sock, stop := startTest(t, dir)
		defer stop()
		check(newWire(t, sock, ""))
	}
	run(func(c *testWire) { c.call("server.rex", M{"enabled": true, "local_only": true}) })
	run(func(c *testWire) {
		if status := c.call("server.rex", M{}); !flag(status, "active") || !flag(status, "local_only") || status["connecting"] != nil {
			t.Fatal(status)
		}
	})
	other, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	run(func(c *testWire) {
		if status := c.call("server.rex", M{}); !flag(status, "enabled") || flag(status, "active") {
			t.Fatal(status)
		}
		c.send(M{"type": "request", "method": "server.rex", "id": "busy", "payload": M{"enabled": true, "local_only": true}})
		if response := c.read(); response["error"] == nil {
			t.Fatal(response)
		}
		if err := other.Close(); err != nil {
			t.Fatal(err)
		}
		if status := c.call("server.rex", M{"enabled": true, "local_only": true}); !flag(status, "active") {
			t.Fatal(status)
		}
		c.call("server.rex", M{"enabled": false})
	})
	run(func(c *testWire) {
		if status := c.call("server.rex", M{}); flag(status, "enabled") || flag(status, "active") {
			t.Fatal(status)
		}
	})
}
