package transfer

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func testListener(t *testing.T, opts object) (*Block, chan object) {
	t.Helper()
	events := make(chan object, 1)
	b, err := New("listen", opts, func(name string, args object) {
		if name == "connection_requested" {
			events <- args
		}
	})
	if errors.Is(err, syscall.EPERM) {
		t.Skip("sandbox prohibits local sockets")
	}
	check(t, err)
	t.Cleanup(b.Close)
	b.SetOwner("caller")
	return b, events
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "rootplex-test-")
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestUnixTunnelPublication(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "forward")
	b, _ := testListener(t, object{"path": path})
	if got := b.tunnel.info()["address"]; got != path {
		t.Fatalf("advertised %q instead of %q", got, path)
	}
	// Check where bind occurred without changing the process umask or
	// racing a connection against startup.
	raw, err := b.tunnel.listener.(syscall.Conn).SyscallConn()
	check(t, err)
	var addr syscall.Sockaddr
	check(t, raw.Control(func(fd uintptr) { addr, err = syscall.Getsockname(int(fd)) }))
	check(t, err)
	bound := addr.(*syscall.SockaddrUnix).Name
	if bound == path {
		t.Fatal("socket bound directly at the public path before chmod")
	}
	if _, err := os.Lstat(bound); !os.IsNotExist(err) {
		t.Fatalf("temporary socket still visible at %q: %v", bound, err)
	}
}

func TestTunnelPair(t *testing.T) {
	for _, network := range []string{"tcp", "unix"} {
		t.Run(network, func(t *testing.T) {
			opts := object{"port": 0}
			if network == "unix" {
				opts = object{"path": filepath.Join(shortTempDir(t), "d", "t.sock")}
			}
			listener, events := testListener(t, opts)
			info, _ := listener.call(t, "info", nil)
			if info["connections"] != 0 || info["last_owner"] != "caller" {
				t.Fatal(info)
			}
			if network == "tcp" {
				host, port, err := net.SplitHostPort(str(info, "address"))
				check(t, err)
				p, err := strconv.Atoi(port)
				check(t, err)
				opts = object{"host": host, "port": p}
			} else {
				fi, err := os.Stat(str(opts, "path"))
				check(t, err)
				if fi.Mode().Perm() != 0600 {
					t.Fatal("socket is not private")
				}
			}
			dial := create(t, "dial", opts)
			dial.SetOwner("caller")
			_, send := dial.call(t, "connect", object{"data_ref_id": "dial"})
			out := make(chan string, 2)
			done := make(chan error, 2)
			request := func() error {
				return send(messages([]byte("hello")), func(buf []byte) error {
					if len(buf) > 0 {
						out <- string(buf)
					}
					return nil
				})
			}
			go func() { done <- request() }()
			var ev object
			select {
			case ev = <-events:
			case err := <-done:
				t.Fatalf("early exit: %v", err)
			case <-time.After(time.Second):
				t.Fatal("no event")
			}
			if ev["client"] != "caller" || ev["ref"] == "" {
				t.Fatal(ev)
			}
			args := object{"data_ref_id": ev["ref"]}
			_, other, err := listener.Call("other", "connect", args)
			check(t, err)
			if err := other(messages(nil), discard); err == nil {
				t.Fatal("unauthorized tunnel connection")
			}
			_, reply := listener.call(t, "connect", args)
			eof := make(chan struct{})
			resp := messages([]byte("world"))
			go func() {
				done <- reply(func() ([]byte, error) {
					<-eof
					return resp()
				}, func(buf []byte) error {
					if len(buf) == 0 {
						close(eof)
					} else {
						out <- string(buf)
					}
					return nil
				})
			}()
			for range 2 {
				select {
				case err := <-done:
					check(t, err)
				case <-time.After(2 * time.Second):
					t.Fatal("deadlock during half-close")
				}
			}
			close(out)
			if <-out != "hello" || <-out != "world" {
				t.Fatal("tunnel traffic not relayed")
			}
			listener.SetOwner("")
			info, _ = listener.call(t, "info", nil)
			if info["last_owner"] != "caller" || info["connections"] != 0 {
				t.Fatal(info)
			}
			listener.Close()
			if network == "unix" {
				if _, err := os.Stat(str(opts, "path")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("socket not unlinked")
				}
			}
		})
	}
}

func TestAgentRouting(t *testing.T) {
	t.Cleanup(Cleanup)
	tmp := shortTempDir(t)
	agent := filepath.Join(tmp, "local-agent")
	check(t, os.WriteFile(agent, nil, 0600))
	t.Setenv("SSH_AUTH_SOCK", agent)
	path := TerminalAgentPath("s1", "t1")
	expect := func(target string) {
		t.Helper()
		a, err := os.Stat(path)
		check(t, err)
		b, err := os.Stat(target)
		check(t, err)
		if !os.SameFile(a, b) {
			t.Fatal("wrong agent target")
		}
	}
	expect(agent)
	listener, _ := testListener(t, object{"session_id": "s1", "ssh_agent": true})
	info, _ := listener.call(t, "info", nil)
	addr := str(info, "address")
	expect(addr)
	if TerminalAgentPath("s2", "t1") != path {
		t.Fatal("terminal lost its stable agent path")
	}
	expect(agent)
	TerminalAgentPath("s1", "t1")
	expect(addr)
	listener.Close()
	expect(agent)
}

func TestCancelTunnel(t *testing.T) {
	listener, events := testListener(t, object{"port": 0})
	info, _ := listener.call(t, "info", nil)
	conn, err := net.DialTimeout("tcp", str(info, "address"), time.Second)
	check(t, err)
	defer conn.Close()
	var ev object
	select {
	case ev = <-events:
	case <-time.After(time.Second):
		t.Fatal("missing connection request")
	}
	_, stream := listener.call(t, "connect", object{"data_ref_id": ev["ref"]})
	done := make(chan error, 1)
	started := make(chan struct{})
	stop := make(chan struct{})
	defer close(stop)
	go func() { done <- stream(func() ([]byte, error) { close(started); <-stop; return nil, io.EOF }, discard) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("no input read")
	}
	listener.SetOwner("")
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stream survived owner disconnect")
	}
}
