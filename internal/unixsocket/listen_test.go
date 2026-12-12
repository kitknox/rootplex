package unixsocket

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "rp-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestPublish(t *testing.T) {
	if os.Getenv("ROOTPLEX_SOCKET_TEST_CHILD") != "1" {
		// umask affects the entire process. Change it only in this test's
		// disposable child, away from any other package tests.
		cmd := exec.Command(os.Args[0], "-test.run=^TestPublish$")
		cmd.Env = append(os.Environ(), "ROOTPLEX_SOCKET_TEST_CHILD=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}
	base := tempDir(t)
	const max = len(syscall.RawSockaddrUnix{}.Path) - 1
	long := filepath.Join(base, strings.Repeat("d", max-len(base)-3))
	if err := os.Mkdir(long, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		dir  string
		mask int
		mode os.FileMode
	}{{base, 0, 0600}, {long, 0077, 0660}, {long, 0777, 0600}} {
		path := filepath.Join(tc.dir, "s")
		old := syscall.Umask(tc.mask)
		l, err := Listen(path, tc.mode)
		if syscall.Umask(old) != tc.mask {
			t.Fatal("listen changed the process umask")
		}
		if err != nil {
			t.Fatal(err)
		}
		if l.Addr().String() != path || l.Addr().Network() != "unix" {
			t.Fatal(l.Addr())
		}
		fi, err := os.Lstat(path)
		if err != nil || fi.Mode().Perm() != tc.mode {
			t.Fatal(fi, err)
		}
		if err := l.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		conn, err := net.DialTimeout("unix", path, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		client, err := l.AcceptUnix()
		conn.Close()
		if err != nil {
			t.Fatal(err)
		}
		client.Close()
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("socket left after close: %v", err)
		}
	}
	if l, err := Listen(filepath.Join(long, "ss"), 0600); err == nil {
		l.Close()
		t.Fatal("published an unreachable path exceeding sockaddr_un")
	}
}

func TestNeverReplace(t *testing.T) {
	dir := tempDir(t)
	path := filepath.Join(dir, "socket")
	l, err := Listen(path, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := Listen(path, 0660); !errors.Is(err, syscall.EADDRINUSE) {
		if second != nil {
			second.Close()
		}
		t.Fatalf("collision: %v", err)
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	next, err := Listen(path, 0600)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("lost replacement listener: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	next.Close()
	if data, err := os.ReadFile(path); err != nil || string(data) != "keep" {
		t.Fatalf("lost replacement file: %v", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 2 {
		t.Fatalf("unexpected staging leftovers: %v, %v", files, err)
	}
}
