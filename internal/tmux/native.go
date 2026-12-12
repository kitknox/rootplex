//go:build tmux

package tmux

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"golang.org/x/sys/unix"
)

// Client describes an invocation of the local tmux executable. The input and
// output descriptors are borrowed for the lifetime of the handler. The name
// supplied by the client is only a label and must never be opened as a path.
type Client struct {
	Args                    []string
	Control, ControlControl bool
	ReadOnly                bool
	Input, Output           *os.File
	TTYName, Term, Cwd      string
	PID                     int
	Host                    map[string]any
	Resize                  <-chan os.Signal

	wire            *nativeWire
	identifyFlags   uint64
	waitExit        bool
	waitLines       <-chan string
	ctx             context.Context
	writeReady      chan [2]uint32
	mu              sync.Mutex
	opened          [3]bool
	ready, detached bool
}

// Ready puts an interactive peer in attached mode and enables SIGWINCH
// forwarding. Control clients stay in command mode for the entire connection.
func (c *Client) Ready() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ready || c.Control {
		return nil
	}
	if err := c.wire.send(msgReady, nil); err != nil {
		return err
	}
	c.ready = true
	return nil
}

// Detach is called after restoring the terminal. Wait for the client's
// acknowledgement in ServeClient before releasing the connection.
func (c *Client) Detach(name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.ready || c.detached {
		return nil
	}
	if err := c.wire.send(msgDetach, append([]byte(nativeLine(name)), 0)); err != nil {
		return err
	}
	c.detached = true
	return nil
}

func nativeLine(message string) string {
	message = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, message)
	if len(message) > nativeMax-nativeHeader-5 {
		message = message[:nativeMax-nativeHeader-5]
	}
	return message
}

// Print requests the client's standard output or error stream once, then
// writes bounded records. Never send a filename for a client to open.
func (c *Client) Print(data []byte, stderr bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.Control {
		_, err := c.Output.Write(data)
		return err
	}
	if c.ready {
		return errors.New("cannot print to an attached tmux command stream")
	}
	stream := uint32(1)
	if stderr {
		stream = 2
	}
	if !c.opened[stream] {
		var open [12]byte
		nativeOrder.PutUint32(open[:], stream)
		nativeOrder.PutUint32(open[4:], stream)
		if err := c.wire.send(msgWriteOpen, open[:]); err != nil {
			return err
		}
		select {
		case ack := <-c.writeReady:
			if ack[0] != stream || ack[1] != 0 {
				return fmt.Errorf("tmux client refused stream %d", stream)
			}
		case <-time.After(10 * time.Second):
			return errors.New("tmux output acknowledgement timed out")
		case <-c.ctx.Done():
			return c.ctx.Err()
		}
		c.opened[stream] = true
	}
	for len(data) > 0 {
		n := min(len(data), nativeMax-nativeHeader-4)
		body := make([]byte, n+4)
		nativeOrder.PutUint32(body, stream)
		copy(body[4:], data[:n])
		if err := c.wire.send(msgWrite, body); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

func (c *Client) listen(resize chan<- os.Signal) error {
	for {
		kind, body, err := c.wire.receive()
		if err != nil {
			return err
		}
		switch kind {
		case msgResize, msgWakeup:
			select {
			case resize <- syscall.SIGWINCH:
			default:
			}
		case msgWriteReady:
			if len(body) != 8 {
				return errors.New("invalid tmux output acknowledgement")
			}
			select {
			case c.writeReady <- [2]uint32{nativeOrder.Uint32(body), nativeOrder.Uint32(body[4:])}:
			default:
				return errors.New("unexpected tmux output acknowledgement")
			}
		case msgExiting:
			return nil
		default:
			return fmt.Errorf("unexpected tmux client record %d", kind)
		}
	}
}

func (c *Client) exit(err error) error {
	// The client may read a final acknowledgement immediately after EXIT.
	// Give back its blocking streams before waking it.
	c.wire.closeFiles()
	var body []byte
	if err != nil {
		body = make([]byte, 4)
		nativeOrder.PutUint32(body, 1)
		body = append(body, nativeLine(err.Error())...)
		body = append(body, 0)
	}
	return c.wire.send(msgExit, body)
}

// ServeClient consumes a pre-authorized Unix connection and owns its lifetime.
// The handler returns a command error to be reported to the client. In -CC
// mode the executable restores its terminal and writes the DCS terminator.
func ServeClient(ctx context.Context, conn *net.UnixConn, handle func(context.Context, *Client) error) error {
	wire := &nativeWire{conn: conn, oob: make([]byte, unix.CmsgSpace(4*256))}
	wire.input = bufio.NewReaderSize(wire, nativeMax)
	defer wire.close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	resize := make(chan os.Signal, 1)
	c := &Client{wire: wire, ctx: child, Resize: resize, writeReady: make(chan [2]uint32, 1), Host: map[string]any{}}
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	if err := c.identify(); err != nil {
		if c.Input != nil && c.Output != nil {
			c.exit(err)
		}
		return err
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return err
	}
	if c.Control {
		stopIO := context.AfterFunc(child, func() {
			c.Input.SetReadDeadline(time.Now())
			c.Output.SetWriteDeadline(time.Now())
		})
		defer stopIO()
	}
	closed := make(chan struct{})
	var readErr error
	go func() {
		readErr = c.listen(resize)
		cancel()
		close(closed)
	}()
	defer func() {
		conn.Close()
		<-closed
	}()
	if c.ControlControl {
		if _, err := c.Output.WriteString("\x1bP1000p"); err != nil {
			return err
		}
	}
	handlerErr := handle(child, c)
	if child.Err() == nil && !c.detached {
		if c.waitExit {
			// The executable owns the acknowledgement read after %exit.
			var flags [8]byte
			nativeOrder.PutUint64(flags[:], c.identifyFlags|1<<33)
			if err := c.wire.send(msgClientFlags, flags[:]); err != nil {
				return err
			}
		}
		if err := c.exit(handlerErr); err != nil {
			return err
		}
	}
	// A command-only client may still be draining a large stdout response.
	// Attached clients send an exiting record and wait for our last reply.
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	<-closed
	if readErr == nil {
		return c.wire.send(msgExited, nil)
	}
	if errors.Is(readErr, io.EOF) || ctx.Err() != nil {
		return nil
	}
	return readErr
}
