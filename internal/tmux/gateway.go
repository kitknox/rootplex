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
	"strings"
	"sync"
	"time"

	"github.com/kitknox/rootplex/internal/cli"
	"github.com/kitknox/rootplex/internal/tui"
	"github.com/kitknox/rootplex/internal/unixsocket"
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
	sequence                 uint64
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
	listener, err := unixsocket.Listen(path, 0600)
	if err != nil {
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
	conn, dial, _, err := cli.OpenPeer(g.Endpoint, g.Label, g.Account, g.Timeout)
	if err != nil {
		return err
	}
	running, cancel := context.WithCancel(ctx)
	defer cancel()
	b := &bridge{
		ctx: running, cancel: cancel, client: c, gateway: g, peer: tui.NewPeer(running, conn, dial, g.Timeout),
		state: &g.state, control: c.Control, readOnly: c.ReadOnly, cwd: c.Cwd, tty: c.name(),
		options: map[string]string{}, subscriptions: map[string]string{},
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
	if err := validateBatch(commands); err != nil {
		return err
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
		if b.detached {
			break
		}
	}
	if b.current == nil || b.detached {
		return nil
	}
	b.peer.Close()
	ctrl, open, revision, err := cli.OpenPeer(g.Endpoint, g.Label, g.Account, g.Timeout)
	if err != nil {
		return err
	}
	defer ctrl.CloseNow()
	s := b.current
	if c.wire == nil {
		return tui.Run(ctrl, s.Key, g.Timeout, b.readOnly, open, c.Host, revision)
	}
	name := s.Name
	joined := func(id, label string) {
		if label != "" {
			name = label
		}
		b.registerSession(id)
	}
	terminal := tui.ClientTerminal{Input: c.Input, Resize: c.Resize, Ready: c.Ready, Switches: b.switches, Joined: joined, Activity: b.touch}
	if err = terminal.Run(running, ctrl, s.Key, g.Timeout, b.readOnly, open, c.Host, revision); err != nil {
		return err
	}
	return c.Detach(name)
}

// Native argv is already shell-tokenized. A semicolon at the end of a
// word completes a command unless the client escaped it.
func splitArgs(args []string) [][]string {
	var result [][]string
	var one []string
	for _, arg := range args {
		word, end := strings.CutSuffix(arg, ";")
		if end && strings.HasSuffix(word, "\\") {
			word, end = strings.TrimSuffix(word, "\\")+";", false
		}
		if word != "" || !end {
			one = append(one, word)
		}
		if end {
			if len(one) > 0 {
				result = append(result, one)
				one = nil
			}
		}
	}
	if len(one) > 0 {
		result = append(result, one)
	}
	return result
}

// A syntax error anywhere in a sequence prevents the earlier commands
// from executing. Resolve targets only at execution time, since earlier
// commands in the sequence may create them.
func validateBatch(commands [][]string) error {
	if len(commands) > 1 {
		for _, args := range commands {
			if _, err := parseCommand(args); err != nil {
				return err
			}
		}
	}
	return nil
}
