//go:build tmux

// Package tmux projects the sessions of a control endpoint onto a local Unix
// socket or a single control-mode stream. No second PTY tree is created.
package tmux

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"rootplex/internal/cli"
	"rootplex/internal/tui"
)

type M = map[string]any

// A gateway owns one namespace. Its selected backend stays fixed for the
// lifetime of the listener, even if the CLI preference changes.
type Gateway struct {
	Endpoint, Label, Account string
	Timeout                  time.Duration
	path                     string
	ids                      idMap
	state                    commandState
	mu                       sync.Mutex
	clients                  map[*bridge]registration
	sequence                 int
}

type registration struct {
	session, name      string
	pid, width, height int
	control, readOnly  bool
	cancel             context.CancelFunc
}

// Listen only accepts clients of the current account. Never replace an
// existing socket, including a running server's default listener.
func (g *Gateway) Listen(ctx context.Context, path string) (func(), error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("the tmux socket needs an absolute path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(path, 0600); err != nil {
		listener.Close()
		return nil, err
	}
	g.path = path
	running, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := listener.AcceptUnix()
			if err != nil {
				return
			}
			if !sameUser(conn) {
				conn.Close()
				continue
			}
			wg.Add(1)
			go func() { defer wg.Done(); _ = ServeClient(running, conn, g.handle) }()
		}
	}()
	return func() { cancel(); listener.Close(); wg.Wait() }, nil
}

func sameUser(conn *net.UnixConn) bool {
	raw, err := conn.SyscallConn()
	if err != nil {
		return false
	}
	ok := false
	return raw.Control(func(fd uintptr) { ok = sameUID(int(fd), os.Geteuid()) }) == nil && ok
}

func (b *bridge) register() {
	b.registerSession(b.current.Key)
}

func (b *bridge) registerSession(key string) {
	g := b.gateway
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.clients == nil {
		g.clients = make(map[*bridge]registration)
	}
	if b.tty == "" {
		g.sequence++
		b.tty = "client-" + strconv.Itoa(g.sequence)
	}
	g.clients[b] = registration{key, b.tty, b.client.PID, b.width, b.height, b.control, b.readOnly, b.cancel}
	g.changedLocked(b)
}

func (b *bridge) unregister() {
	g := b.gateway
	g.mu.Lock()
	if _, registered := g.clients[b]; registered {
		delete(g.clients, b)
		g.changedLocked(b)
	}
	g.mu.Unlock()
}

func (g *Gateway) changed(origin *bridge) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.changedLocked(origin)
}

func (g *Gateway) changedLocked(origin *bridge) {
	for other, c := range g.clients {
		if other != origin && c.control {
			select {
			case other.refreshView <- struct{}{}:
			default:
			}
		}
	}
}
func (b *bridge) clients() []M {
	g := b.gateway
	g.mu.Lock()
	defer g.mu.Unlock()
	result := make([]M, 0, len(g.clients))
	for other, c := range g.clients {
		if !c.control && other.client.Input != nil {
			size, err := unix.IoctlGetWinsize(int(other.client.Input.Fd()), unix.TIOCGWINSZ)
			if err == nil && size.Col > 0 && size.Row > 0 {
				c.width, c.height = int(size.Col), int(size.Row)
			}
		}
		result = append(result, M{"name": c.name, "tty": c.name, "pid": c.pid, "session_id": c.session, "width": c.width, "height": c.height, "control": c.control, "read_only": c.readOnly})
	}
	return result
}
func (b *bridge) detachOthers(target string, allButSelf bool) error {
	if target == "" && b.current != nil {
		target = b.current.Key
	}
	g := b.gateway
	g.mu.Lock()
	defer g.mu.Unlock()
	matched := false
	for other, c := range g.clients {
		if target != "" && c.session != target && c.name != target {
			continue
		}
		if other == b && allButSelf {
			continue
		}
		matched = true
		if other == b {
			b.detached = true
		} else {
			c.cancel()
		}
	}
	if !matched && !allButSelf {
		return errors.New("no matching client on this listener")
	}
	return nil
}

func (b *bridge) switchPeer(name, session string) error {
	if b.readOnly {
		return errors.New("a read-only connection cannot switch another client")
	}
	g := b.gateway
	g.mu.Lock()
	var target *bridge
	for peer, client := range g.clients {
		if peer != b && (name == "" || client.name == name) {
			if target != nil {
				g.mu.Unlock()
				return errors.New("identify the client to switch with -c")
			}
			target = peer
		}
	}
	g.mu.Unlock()
	if target == nil {
		return errors.New("no matching client on this listener")
	}
	ctx, cancel := context.WithTimeout(b.ctx, g.Timeout)
	defer cancel()
	done := make(chan error, 1)
	select {
	case <-target.ctx.Done():
		return errors.New("target client detached")
	case <-ctx.Done():
		return ctx.Err()
	case target.switches <- tui.SessionChange{ID: session, Result: done}:
	}
	select {
	case <-target.ctx.Done():
		return errors.New("target client detached")
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		return err
	}
}

// Run is the direct stdio entry point used by launch commands over SSH.
func (g *Gateway) Run(ctx context.Context, args []string) error {
	cwd, _ := os.Getwd()
	c := &Client{PID: os.Getpid(), Input: os.Stdin, Output: os.Stdout, Host: cli.LocalContext(), Cwd: cwd}
	for len(args) > 0 {
		switch args[0] {
		case "-C", "-CC":
			c.ControlControl = c.Control || args[0] == "-CC"
			c.Control = true
		case "-u", "-2":
		default:
			c.Args = args
			return g.direct(ctx, c)
		}
		args = args[1:]
	}
	return g.direct(ctx, c)
}

func (g *Gateway) direct(ctx context.Context, c *Client) error {
	c.ctx = ctx
	if c.Control {
		if c.ControlControl {
			restore, err := tui.RawControl(c.Input)
			if err != nil {
				return err
			}
			defer restore()
			if _, err = c.Output.WriteString("\x1bP1000p"); err != nil {
				return err
			}
			defer c.Output.WriteString("\x1b\\")
		}
		defer func() {
			if _, err := c.Output.WriteString("%exit\n"); err != nil {
				return
			}
			for c.waitExit && c.waitLines != nil {
				select {
				case <-ctx.Done():
					return
				case line := <-c.waitLines:
					if line == "" {
						return
					}
				}
			}
		}()
	}
	return g.handle(ctx, c)
}

func (g *Gateway) handle(ctx context.Context, c *Client) error {
	conn, dial, err := cli.OpenPeer(g.Endpoint, g.Label, g.Account, g.Timeout)
	if err != nil {
		return err
	}
	running, cancel := context.WithCancel(ctx)
	defer cancel()
	b := &bridge{
		ctx: running, cancel: cancel, client: c, gateway: g, peer: tui.NewPeer(running, conn, dial, g.Timeout),
		state: &g.state, control: c.Control, readOnly: c.ReadOnly, cwd: c.Cwd, tty: c.TTYName,
		options: map[string]string{}, subscriptions: map[string]string{}, outputFlags: map[int]string{},
		width: 80, height: 24, streams: map[string]*paneFeed{}, output: make(chan outputChunk, 128),
		refreshView: make(chan struct{}, 1),
		switches:    make(chan tui.SessionChange),
	}
	defer b.unregister()
	defer b.peer.Close()
	defer b.stopStreams()
	if err = b.reload(); err != nil {
		return err
	}
	args := c.Args
	if len(args) == 0 {
		args = []string{"new-session"}
	}
	commands := splitArgs(args)
	if c.Control {
		return b.runControl(commands)
	}
	for _, cmd := range commands {
		out, e := b.execute(cmd)
		if e != nil {
			return e
		}
		if out != "" {
			if c.wire == nil {
				_, e = fmt.Fprint(c.Output, out)
			} else {
				e = c.Print([]byte(out), false)
			}
			if e != nil {
				return e
			}
		}
		if b.changed {
			if e = b.reload(); e != nil {
				return e
			}
		}
	}
	if b.current == nil || b.detached {
		return nil
	}
	b.peer.Close()
	ctrl, open, err := cli.OpenPeer(g.Endpoint, g.Label, g.Account, g.Timeout)
	if err != nil {
		return err
	}
	defer ctrl.CloseNow()
	s := b.current
	if c.wire == nil {
		return tui.Run(ctrl, s.Key, g.Timeout, b.readOnly, open, c.Host)
	}
	name := s.Name
	joined := func(id, label string) {
		if label != "" {
			name = label
		}
		b.registerSession(id)
	}
	terminal := tui.ClientTerminal{Input: c.Input, Resize: c.Resize, Ready: c.Ready, Switches: b.switches, Joined: joined}
	if err = terminal.Run(running, ctrl, s.Key, g.Timeout, b.readOnly, open, c.Host); err != nil {
		return err
	}
	return c.Detach(name)
}

func splitArgs(args []string) [][]string {
	var result [][]string
	var one []string
	for _, arg := range args {
		if arg == ";" {
			if len(one) > 0 {
				result = append(result, one)
				one = nil
			}
		} else {
			one = append(one, arg)
		}
	}
	if len(one) > 0 {
		result = append(result, one)
	}
	return result
}
