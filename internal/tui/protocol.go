// Package tui implements the interactive terminal client.
package tui

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	ws "github.com/coder/websocket"

	"github.com/kitknox/rootplex/internal/wire"
)

func lookup(v any) M            { m, _ := v.(M); return m }
func text(m M, k string) string { s, _ := m[k].(string); return s }
func values(v any) []any        { a, _ := v.([]any); return a }

type dialFunc func(context.Context, string, string) (*ws.Conn, error)

// All requests originate on the UI loop. A dedicated reader can notify the
// loop when another client has changed the layout, even while input is idle.
type channel struct {
	ctx       context.Context
	ctrl      *ws.Conn
	dial      dialFunc
	timeout   time.Duration
	serial    int
	responses chan M
	changed   chan struct{}
	ended     chan struct{}
	err       error
}

func newChannel(ctx context.Context, conn *ws.Conn, dial dialFunc, timeout time.Duration) *channel {
	c := &channel{
		ctx: ctx, ctrl: conn, dial: dial, timeout: timeout,
		responses: make(chan M, 2), changed: make(chan struct{}, 1), ended: make(chan struct{}),
	}
	go c.read()
	return c
}

func (c *channel) read() {
	defer close(c.ended)
	for {
		_, body, err := c.ctrl.Read(c.ctx)
		if err != nil {
			c.err = err
			return
		}
		var m M
		if err := json.Unmarshal(body, &m); err != nil {
			c.err = err
			return
		}
		switch m["type"] {
		case "event":
			ev := lookup(m["payload"])
			if ev["type"] == "session_event" {
				ev = lookup(lookup(ev["payload"])["event"])
			}
			switch ev["type"] {
			case "session_created", "session_destroyed", "session_view_changed", "session_label_changed", "event_dropped":
				select {
				case c.changed <- struct{}{}:
				default:
				}
			}
		case "response":
			select {
			case c.responses <- m:
			case <-c.ctx.Done():
				return
			}
		}
	}
}

func (c *channel) call(method string, args M) (M, error) {
	c.serial++
	id := "attach-" + strconv.Itoa(c.serial)
	payload, e := json.Marshal(M{"id": id, "type": "request", "method": method, "payload": args})
	if e != nil {
		return nil, e
	}
	ctx, cancel := context.WithTimeout(c.ctx, c.timeout)
	defer cancel()
	if e = c.ctrl.Write(ctx, ws.MessageText, payload); e != nil {
		return nil, e
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.ended:
			return nil, c.err
		case m := <-c.responses:
			if m["id"] != id {
				continue
			}
			if problem := lookup(m["error"]); problem != nil {
				if problem["code"] == "session_not_found" && method == "session.view" {
					return nil, errDetach
				}
				return nil, errors.New(wire.DisplayLine(text(problem, "message")))
			}
			return lookup(m["payload"]), nil
		}
	}
}

func (c *channel) open(sid, bid string) (*ws.Conn, uint64, error) {
	response, err := c.call("data.connect", M{"session_id": sid, "block_id": bid, "data_ref_id": "terminal", "subprotocol": wire.TerminalStream})
	if err != nil {
		return nil, 0, err
	}
	key, err := base64.RawURLEncoding.DecodeString(text(response, "ticket"))
	if err != nil || len(key) != 16 {
		return nil, 0, errors.New("malformed terminal ticket")
	}
	ctx, cancel := context.WithTimeout(c.ctx, c.timeout)
	defer cancel()
	sock, err := c.dial(ctx, "/api/data", wire.TerminalStream)
	if err != nil {
		return nil, 0, err
	}
	if err = sock.Write(ctx, ws.MessageBinary, append([]byte{1}, key...)); err == nil {
		var welcome []byte
		_, welcome, err = sock.Read(ctx)
		if err == nil && len(welcome) == 32 && welcome[0] == 0x81 {
			return sock, binary.LittleEndian.Uint64(welcome[24:]), nil
		}
		if err == nil {
			err = errors.New("terminal stream unavailable")
		}
	}
	sock.CloseNow()
	return nil, 0, err
}

type streamParser struct {
	prefix, pending []byte
}

func newParser(nonce uint64) streamParser {
	return streamParser{prefix: fmt.Appendf(nil, wire.APCPrefix+"%d;", nonce)}
}

// Only consume a complete server message with our nonce. A partial match or
// a different nonce can be application output, including graphics commands.
func (p *streamParser) feed(data []byte, output func([]byte) error, message func(M) error) error {
	if len(p.pending) > 0 {
		data = append(p.pending, data...)
		p.pending = nil
	}
	for len(data) > 0 {
		i := bytes.Index(data, p.prefix)
		if i < 0 {
			n := min(len(p.prefix)-1, len(data))
			for n > 0 && !bytes.Equal(data[len(data)-n:], p.prefix[:n]) {
				n--
			}
			if n > 0 {
				p.pending = bytes.Clone(data[len(data)-n:])
			}
			if n == len(data) {
				return nil
			}
			return output(data[:len(data)-n])
		}
		if i > 0 {
			if err := output(data[:i]); err != nil {
				return err
			}
		}
		data = data[i:]
		rest := data[len(p.prefix):]
		end := bytes.Index(rest, []byte("\x1b\\"))
		if end < 0 {
			if len(rest) > 1<<20 {
				return errors.New("oversized stream message")
			}
			p.pending = bytes.Clone(data)
			return nil
		}
		var m M
		if err := json.Unmarshal(rest[:end], &m); err != nil {
			return err
		}
		if err := message(m); err != nil {
			return err
		}
		data = rest[end+2:]
	}
	return nil
}
