//go:build tmux

package tmux

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/kitknox/rootplex/internal/terminal"
)

func nativePair(t *testing.T) (*net.UnixConn, *net.UnixConn) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	var pair [2]*net.UnixConn
	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "socket")
		c, err := net.FileConn(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		pair[i] = c.(*net.UnixConn)
		t.Cleanup(func() { c.Close() })
	}
	return pair[0], pair[1]
}

func nativeRecord(kind uint32, payload []byte, flag uint32) []byte {
	raw := nativeOrder.AppendUint32(nil, kind)
	raw = nativeOrder.AppendUint32(raw, uint32(nativeHeader+len(payload))|flag)
	raw = nativeOrder.AppendUint32(raw, nativeProtocol)
	raw = nativeOrder.AppendUint32(raw, 0)
	return append(raw, payload...)
}

func TestNativeRightsCleanup(t *testing.T) {
	client, server := nativePair(t)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	// The first right belongs to a file. The duplicate input record must
	// release both this file and the unclaimed second right.
	frame := nativeRecord(msgStdin, nil, 1<<31)
	rights := unix.UnixRights(int(w.Fd()), int(w.Fd()))
	_, _, err = client.WriteMsgUnix(append(frame, frame...), rights, nil)
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	client.CloseWrite()
	if err = ServeClient(t.Context(), server, nil); err == nil {
		t.Fatal("duplicate descriptor accepted")
	}
	r.SetReadDeadline(time.Now().Add(time.Second))
	if _, err = r.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("descriptor leak: %v", err)
	}
}

func TestNativeControlDisconnect(t *testing.T) {
	client, server := nativePair(t)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	// Both ends are shared with the server. Start with a blocking reader
	// and a nonblocking writer, and check that neither is changed on exit.
	rfd, wfd := r.Fd(), w.Fd()
	if err := unix.SetNonblock(int(wfd), true); err != nil {
		t.Fatal(err)
	}
	nonblocking := func(fd uintptr) bool {
		t.Helper()
		flags, err := unix.FcntlInt(fd, unix.F_GETFL, 0)
		if err != nil {
			t.Fatal(err)
		}
		return flags&unix.O_NONBLOCK != 0
	}
	raw := bytes.Join([][]byte{
		nativeRecord(msgLongFlags, nativeOrder.AppendUint64(nil, flagControl), 0),
		nativeRecord(msgStdin, nil, 1<<31),
		nativeRecord(msgStdout, nil, 1<<31),
		nativeRecord(msgIdentified, nil, 0),
		nativeRecord(msgCommand, make([]byte, 4), 0),
	}, nil)
	_, _, err = client.WriteMsgUnix(raw, unix.UnixRights(int(rfd), int(wfd)), nil)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- ServeClient(t.Context(), server, func(_ context.Context, c *Client) error {
			close(entered)
			_, err := c.Input.Read(make([]byte, 1))
			return err
		})
	}()
	select {
	case <-entered:
		client.Close()
	case err := <-done:
		t.Fatalf("handshake failed: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("handshake timed out")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("disconnect left control input blocked")
	}
	if nonblocking(rfd) || !nonblocking(wfd) {
		t.Fatal("disconnect changed the client's file status flags")
	}
}

func TestNativeBlockedOutputShutdown(t *testing.T) {
	client, server := nativePair(t)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	rfd, wfd := int(r.Fd()), int(w.Fd())
	raw := bytes.Join([][]byte{
		nativeRecord(msgLongFlags, nativeOrder.AppendUint64(nil, flagControl), 0),
		nativeRecord(msgStdin, nil, 1<<31),
		nativeRecord(msgStdout, nil, 1<<31),
		nativeRecord(msgIdentified, nil, 0),
		nativeRecord(msgCommand, make([]byte, 4), 0),
	}, nil)
	if _, _, err = client.WriteMsgUnix(raw, unix.UnixRights(rfd, wfd), nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- ServeClient(ctx, server, func(_ context.Context, c *Client) error {
			_, err := c.Output.Write(make([]byte, 4<<20))
			return err
		})
	}()
	// Waiting for the first byte guarantees the handler is writing. Leave
	// the pipe full so only cancellation can wake the writer.
	if n, err := unix.Poll([]unix.PollFd{{Fd: int32(rfd), Events: unix.POLLIN}}, 2000); err != nil || n != 1 {
		t.Fatalf("control stream never started: %d %v", n, err)
	}
	cancel()
	client.SetReadDeadline(time.Now().Add(2 * time.Second))
	var header [nativeHeader]byte
	if _, err = io.ReadFull(client, header[:]); err != nil || nativeOrder.Uint32(header[:]) != msgShutdown {
		t.Fatalf("missing shutdown message: %x %v", header, err)
	}
	for _, fd := range []int{rfd, wfd} {
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
		if err != nil || flags&unix.O_NONBLOCK != 0 {
			t.Fatalf("control stream %d was not restored before shutdown: %d %v", fd, flags, err)
		}
	}
	client.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("control output stalled shutdown")
	}
}

func TestNativeArguments(t *testing.T) {
	args := nativeOrder.AppendUint32(nil, 4)
	args = append(args, "new-session\x00-s\x00with space\x00\x00"...)
	got, err := nativeArgs(args)
	if err != nil || !slices.Equal(got, []string{"new-session", "-s", "with space", ""}) {
		t.Fatalf("argv %q: %v", got, err)
	}
	for _, malformed := range [][]byte{nil, args[:4], args[:len(args)-1], append(args, 'x'), nativeOrder.AppendUint32(nil, ^uint32(0))} {
		if _, err := nativeArgs(malformed); err == nil {
			t.Fatalf("accepted invalid vector %q", malformed)
		}
	}
}

func TestNativeProtocolState(t *testing.T) {
	for _, tc := range []struct {
		name    string
		kind    uint32
		payload []byte
	}{
		{"resize payload", msgResize, []byte{0}},
		{"wakeup payload", msgWakeup, []byte{0}},
		{"exit payload", msgExiting, []byte{0}},
		{"unsolicited output acknowledgement", msgWriteReady, nativeOrder.AppendUint32(nativeOrder.AppendUint32(nil, 1), 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, server := nativePair(t)
			frame := nativeRecord(tc.kind, tc.payload, 0)
			if _, err := client.Write(append(frame, nativeRecord(msgExiting, nil, 0)...)); err != nil {
				t.Fatal(err)
			}
			wire := &nativeWire{conn: server, identified: true}
			wire.input = bufio.NewReader(wire)
			c := Client{wire: wire, writeReady: make(chan [2]uint32, 1)}
			if err := c.listen(nil); err == nil {
				t.Fatalf("accepted unexpected client record %d", tc.kind)
			}
		})
	}
	client, server := nativePair(t)
	if _, err := client.Write(nativeRecord(msgTerm, []byte("first\x00second\x00"), 0)); err != nil {
		t.Fatal(err)
	}
	client.CloseWrite()
	if err := ServeClient(t.Context(), server, nil); err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("accepted malformed terminal metadata: %v", err)
	}
}

func TestNativeLineBoundaries(t *testing.T) {
	if got := nativeLine("abc界é", 5); got != "abc" {
		t.Fatalf("partial UTF-8 glyph: %q", got)
	}
	if got := nativeLine("abc界é", 6); got != "abc界" {
		t.Fatalf("missing complete glyph: %q", got)
	}
	if got := nativeLine("ab\ncd\x1b", 6); got != "ab cd " {
		t.Fatalf("control bytes in notice: %q", got)
	}
}

func TestNativeInputRequired(t *testing.T) {
	input, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	c := &Client{wire: &nativeWire{}, Input: input, TTYName: "/dev/tty"}
	if err := c.checkTTY(); err == nil {
		t.Fatal("accepted a nonterminal input descriptor")
	}
	c.Control = true
	if err := c.checkTTY(); err != nil {
		t.Fatalf("control mode requires no tty: %v", err)
	}
}

// Exercise the real client, including the descriptor handoff. -N prevents
// the executable from starting a server of its own.
func TestNativeClient(t *testing.T) {
	client := os.Getenv("ROOTPLEX_TEST_TMUX")
	if client == "" {
		var err error
		client, err = exec.LookPath("tmux")
		if err != nil {
			t.Skip("tmux client unavailable")
		}
	}
	client, err := filepath.Abs(client)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("/tmp", "rp-native-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "tmux.sock")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if errors.Is(err, syscall.EPERM) {
		t.Skip("sandbox prohibits Unix sockets")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	t.Run("wait-exit", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, client, "-N", "-S", path, "-C", "attach")
		cmd.Dir = dir
		cmd.Env = []string{"HOME=" + dir, "TERM=xterm", "SHELL=/bin/sh"}
		input, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		defer input.Close()
		output, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err = cmd.Start(); err != nil {
			t.Fatal(err)
		}
		l.SetDeadline(time.Now().Add(3 * time.Second))
		conn, err := l.AcceptUnix()
		if err != nil {
			cancel()
			cmd.Wait()
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			done <- ServeClient(ctx, conn, func(_ context.Context, c *Client) error {
				c.waitExit = true
				return nil
			})
		}()
		if line, err := bufio.NewReader(output).ReadString('\n'); err != nil || line != "%exit\n" {
			cancel()
			cmd.Wait()
			t.Fatalf("expected exit notice, got %q: %v", line, err)
		}
		exited := make(chan error, 1)
		go func() { exited <- cmd.Wait() }()
		select {
		case err := <-exited:
			t.Fatalf("client exited before acknowledgement: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
		if _, err := io.WriteString(input, "\n"); err != nil {
			t.Fatal(err)
		}
		if err := <-exited; err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
	t.Run("cc", func(t *testing.T) {
		t.Setenv("HOME", dir)
		t.Setenv("ROOTPLEX_TERM", "xterm")
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		exited := make(chan map[string]any, 1)
		term, err := terminal.Start(terminal.Options{
			Args: map[string]any{
				"shell":   "none",
				"command": []string{client, "-N", "-S", path, "-CC", "attach"},
			},
			Emit: func(name string, event map[string]any) {
				if name == "child_exited" {
					exited <- event
				}
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer term.Close()
		var output bytes.Buffer
		stop, err := term.Subscribe(1, "", func(chunk []byte) { output.Write(chunk) })
		if err != nil {
			t.Fatal(err)
		}
		l.SetDeadline(time.Now().Add(3 * time.Second))
		conn, err := l.AcceptUnix()
		if err != nil {
			t.Fatal(err)
		}
		err = ServeClient(ctx, conn, func(ctx context.Context, c *Client) error {
			if !c.ControlControl || c.TTYName == "" {
				return errors.New("expected a control tty")
			}
			if _, err := term.Call("write", map[string]any{"data": "hello\r"}); err != nil {
				return err
			}
			line, err := bufio.NewReader(c.Input).ReadString('\n')
			if err != nil || line != "hello\n" {
				return fmt.Errorf("control read %q: %v", line, err)
			}
			_, err = c.Output.WriteString("control-ok\n")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		select {
		case report := <-exited:
			stop()
			if report["exit_code"] != 0 || !bytes.Contains(output.Bytes(), []byte("\x1bP1000pcontrol-ok\r\n%exit\r\n\x1b\\")) {
				t.Fatalf("unexpected control output or exit %v: %q", report, output.Bytes()[max(0, output.Len()-256):])
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	})
	for _, mode := range []string{"list", "error", "control", "attach", "long-label", "signal", "shutdown"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			args := []string{"-N", "-S", path}
			if mode == "control" {
				args = append(args, "-C")
			}
			argv := []string{"display-message", "-p", "a b"}
			cmd := exec.CommandContext(ctx, client, append(args, argv...)...)
			cmd.Dir = dir
			cmd.Env = []string{
				"HOME=" + dir, "TERM=xterm", "SHELL=/bin/sh",
				"ROOTPLEX_BLOCK_ID=outer", "REX_BLOCK_ID=stale", "REX_BLOCK=previous",
				"REX_SESSION_ID=parent", "REX_SESSION=previous",
			}
			cmd.Stdin = strings.NewReader("list-panes\n")
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			l.SetDeadline(time.Now().Add(3 * time.Second))
			conn, err := l.AcceptUnix()
			if err != nil {
				cancel()
				cmd.Wait()
				t.Fatal(err, stderr.String())
			}
			large := strings.Repeat("0123456789\n", 20000)
			serverCtx, stopServer := context.WithCancel(ctx)
			defer stopServer()
			err = ServeClient(serverCtx, conn, func(ctx context.Context, c *Client) error {
				if !slices.Equal(argv, c.Args) || c.Host["block_id"] != "outer" || c.Host["session_id"] != "parent" || c.Term != "xterm" || c.Cwd == "" || c.PID != cmd.Process.Pid {
					return fmt.Errorf("unexpected identification %q %v %d", c.Args, c.Host, c.PID)
				}
				switch mode {
				case "control":
					line, err := bufio.NewReader(c.Input).ReadString('\n')
					if !c.Control || c.ControlControl || line != "list-panes\n" || err != nil {
						return fmt.Errorf("control input %q: %v", line, err)
					}
					_, err = io.WriteString(c.Output, "pane\n")
					return err
				case "error":
					return errors.New("no such pane")
				case "attach", "long-label", "signal", "shutdown":
					if err := c.Ready(); err != nil {
						return err
					}
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-c.Resize:
					}
					switch mode {
					case "long-label":
						return c.Detach("ab" + strings.Repeat("界", 100))
					case "signal":
						if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
							return err
						}
						<-ctx.Done()
					case "shutdown":
						stopServer()
						<-ctx.Done()
					}
					return c.Detach("work")
				default:
					if err := c.Print([]byte(large), false); err != nil {
						return err
					}
					if err := c.Print([]byte("done\n"), false); err != nil {
						return err
					}
					return c.Print([]byte("warning\n"), true)
				}
			})
			clientErr := cmd.Wait()
			expectFailure := mode == "error" || mode == "signal" || mode == "shutdown"
			if err != nil || expectFailure != (clientErr != nil) {
				t.Fatalf("server %v, client %v: %s", err, clientErr, stderr.String())
			}
			switch mode {
			case "list":
				if stdout.String() != large+"done\n" || stderr.String() != "warning\n" {
					t.Fatalf("stdout %d bytes, stderr %q", stdout.Len(), stderr.String())
				}
			case "error":
				if !strings.Contains(stderr.String(), "no such pane") {
					t.Fatalf("stderr %q", stderr.String())
				}
			case "control":
				if stdout.String() != "pane\n%exit\n" {
					t.Fatalf("control exit %q", stdout.String())
				}
			case "attach":
				if !strings.Contains(stdout.String(), "detached") {
					t.Fatalf("detach %q", stdout.String())
				}
			case "long-label":
				if !utf8.Valid(stdout.Bytes()) || !strings.Contains(stdout.String(), "ab界") {
					t.Fatalf("invalid detach notice: %q", stdout.String())
				}
			case "signal":
				if strings.TrimSpace(stdout.String()) != "[terminated]" {
					t.Fatalf("lost client exit reason: %q", stdout.String())
				}
			case "shutdown":
				if strings.TrimSpace(stdout.String()) != "[server exited]" {
					t.Fatalf("unclean listener shutdown: %q", stdout.String())
				}
			}
		})
	}
}
