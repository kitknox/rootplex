//go:build tmux

package tmux

import (
	"context"
	"errors"
	"time"

	ws "github.com/coder/websocket"
	"github.com/kitknox/rootplex/internal/terminal"
)

type paneFeed struct {
	ctx            context.Context
	cancel         context.CancelFunc
	conn           *ws.Conn
	mirror         *terminal.Mirror
	parse          func([]byte, func([]byte) error, func(M) error) error
	session, key   string
	id, cols, rows int
	owned          bool
}

type outputChunk struct {
	feed       *paneFeed
	bytes      []byte
	cols, rows int
	at         time.Time
	err        error
}

func (b *bridge) openFeed(p *Pane) (*paneFeed, []byte, error) {
	sid := p.Window.Session.Key
	if err := b.join(sid); err != nil {
		return nil, nil, err
	}
	conn, parse, err := b.peer.Open(sid, p.Key)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithCancel(b.ctx)
	f := &paneFeed{ctx: ctx, cancel: cancel, conn: conn, mirror: terminal.NewMirror(), parse: parse, session: sid, key: p.Key, id: p.ID}
	deadline, stop := context.WithTimeout(ctx, b.gateway.Timeout)
	defer stop()
	for {
		kind, chunk, err := conn.Read(deadline)
		if err == nil && kind != ws.MessageBinary {
			err = errors.New("expected a binary pane snapshot")
		}
		if err != nil {
			f.close()
			return nil, nil, err
		}
		rest, done, err := f.mirror.Snapshot(chunk)
		if err != nil {
			f.close()
			return nil, nil, err
		}
		if done {
			if err = f.mirror.SetControlCursorDefault(); err != nil {
				f.close()
				return nil, nil, err
			}
			return f, rest, nil
		}
	}
}
func (f *paneFeed) close() {
	f.cancel()
	f.conn.CloseNow()
	f.mirror.Close()
}

// The reader only removes transport framing. The command loop feeds each
// chunk to the mirror immediately before forwarding it, so a concurrent
// capture cannot include output which is still queued for delivery.
func (f *paneFeed) run(out chan<- outputChunk, rest []byte) {
	emit := func(c outputChunk) error {
		c.feed = f
		c.at = time.Now()
		select {
		case out <- c:
			return nil
		case <-f.ctx.Done():
			return f.ctx.Err()
		}
	}
	output := func(data []byte) error {
		for len(data) > 0 {
			n := min(len(data), 8192)
			if err := emit(outputChunk{bytes: data[:n]}); err != nil {
				return err
			}
			data = data[n:]
		}
		return nil
	}
	message := func(data M) error {
		if data["type"] == "resize" {
			x, _ := data["cols"].(float64)
			y, _ := data["rows"].(float64)
			return emit(outputChunk{cols: int(x), rows: int(y)})
		}
		return nil
	}
	for {
		if err := f.parse(rest, output, message); err != nil {
			emit(outputChunk{err: err})
			return
		}
		kind, chunk, err := f.conn.Read(f.ctx)
		if err == nil && kind != ws.MessageBinary {
			err = errors.New("unexpected text on pane stream")
		}
		if err != nil {
			emit(outputChunk{err: err})
			return
		}
		rest = chunk
	}
}
