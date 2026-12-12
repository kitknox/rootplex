package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	ws "github.com/coder/websocket"

	"rootplex/internal/terminal"
	"rootplex/internal/wire"
)

var errDetach = errors.New("detached")

type chunk struct {
	source *paneStream
	data   []byte
	err    error
}

type paneStream struct {
	bid                string
	sock               *ws.Conn
	mirror             *terminal.Mirror
	parser             streamParser
	ctx                context.Context
	cancel             context.CancelFunc
	cols, rows, scroll int
	ready, dirty       bool
	ended              string
}

func (p *paneStream) read(queue chan<- chunk) {
	for {
		kind, data, e := p.sock.Read(p.ctx)
		if e == nil && kind != ws.MessageBinary {
			e = errors.New("expected binary pane output")
		}
		select {
		case queue <- chunk{p, data, e}:
		case <-p.ctx.Done():
			return
		}
		if e != nil {
			return
		}
	}
}

func (p *paneStream) close() {
	p.cancel()
	p.sock.CloseNow()
	p.mirror.Close()
}

func (p *paneStream) feed(data []byte) error {
	if !p.ready {
		var err error
		data, p.ready, err = p.mirror.Snapshot(data)
		if err != nil || !p.ready {
			return err
		}
	}
	p.dirty = true
	return p.parser.feed(data, func(data []byte) error {
		_, err := p.mirror.Feed(data)
		return err
	}, func(m M) error {
		switch m["type"] {
		case "resize":
			cols, _ := m["cols"].(float64)
			rows, _ := m["rows"].(float64)
			return p.mirror.Resize(int(cols), int(rows))
		case "child_exited":
			p.ended = fmt.Sprintf("Process exited (%v)   Ctrl-B x to close", m["exit_code"])
		}
		return nil
	})
}

type ui struct {
	*channel
	tty                          *TTY
	readOnly                     bool
	sid                          string
	view                         M
	screen                       Screen
	display                      Display
	panes                        map[string]*paneStream
	frames                       map[string]terminal.Frame
	chunks                       chan chunk
	retry                        time.Time
	previousWindow, previousPane string
	dirty                        bool
	note                         string
	noteUntil                    time.Time
	prefix                       bool
	drag                         *Divider
	mode, entry                  string
	choice                       int
	options                      []M
	buffer                       string
	copyRow, copyStart           int
}

// Run owns the control connection after target selection. All state changes
// and native terminal updates run on the UI loop.
func Run(control *ws.Conn, sid string, timeout time.Duration, readOnly bool, dial dialFunc) (err error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGQUIT)
	defer stop()
	c := &channel{ctx: ctx, ctrl: control, timeout: timeout, dial: dial, responses: make(chan M, 2), changed: make(chan struct{}, 1), ended: make(chan struct{})}
	go c.read()
	defer control.Close(ws.StatusNormalClosure, "")
	tty, err := OpenTTY()
	if err != nil {
		return err
	}
	defer func() {
		if e := tty.Close(); err == nil {
			err = e
		}
	}()
	u := &ui{channel: c, sid: sid, tty: tty, readOnly: readOnly, panes: map[string]*paneStream{}, frames: map[string]terminal.Frame{}, chunks: make(chan chunk, 64)}
	defer u.dropAll()
	if err = u.switchSession(sid); err != nil {
		return err
	}
	err = u.loop()
	if errors.Is(err, errDetach) || ctx.Err() != nil {
		return nil
	}
	return err
}

func (u *ui) dropAll() {
	for _, p := range u.panes {
		p.close()
	}
	clear(u.panes)
	clear(u.frames)
}

func (u *ui) switchSession(sid string) error {
	r, e := u.call("session.attach", M{"session_id": sid})
	if e != nil {
		return e
	}
	if u.sid != sid {
		u.dropAll()
		u.call("session.detach", M{"session_id": u.sid})
		u.previousWindow = ""
		u.previousPane = ""
		u.sid = sid
	}
	u.view = lookup(r["view"])
	return u.arrange()
}

func (u *ui) refresh() error {
	v, err := u.call("session.view", M{"session_id": u.sid})
	if err != nil {
		return err
	}
	u.view = v
	return u.arrange()
}

func (u *ui) block(bid, method string, args M) error {
	_, err := u.call(wire.Terminal+"."+method, M{"session_id": u.sid, "block_id": bid, "args": args})
	return err
}

func (u *ui) arrange() error {
	cols, rows, e := u.tty.Size()
	if e != nil {
		return e
	}
	old := u.screen
	s := Layout(u.view, cols, rows)
	if old.Window != "" && s.Window != old.Window {
		u.previousWindow = old.Window
	}
	if old.Focused != "" && s.Focused != old.Focused {
		u.previousPane = old.Focused
		if u.mode == "copy" || u.mode == "close" || u.mode == "kill" {
			u.mode = ""
		}
	}
	u.screen = s
	u.dirty = true
	visible := map[string]bool{}
	var acquire []string
	for _, cell := range s.Panes {
		if !strings.HasPrefix(cell.Flavor, wire.Terminal+".") || cell.W <= 0 || cell.H <= 0 {
			continue
		}
		visible[cell.ID] = true
		if u.panes[cell.ID] == nil {
			acquire = append(acquire, cell.ID)
		}
	}
	var release []string
	for id, p := range u.panes {
		if !visible[id] {
			p.close()
			delete(u.panes, id)
			delete(u.frames, id)
			release = append(release, id)
		}
	}
	if !u.readOnly {
		if len(release) > 0 {
			// A block may already have disappeared from the session.
			for _, id := range release {
				u.call("session.disown_block", M{"session_id": u.sid, "block_ids": []string{id}})
			}
		}
		if len(acquire) > 0 {
			if _, e = u.call("session.own_block", M{"session_id": u.sid, "block_ids": acquire, "mode": "take"}); e != nil {
				u.retry = time.Now().Add(time.Second)
				u.flash(e.Error())
				return nil
			}
		}
	}
	for _, cell := range s.Panes {
		if !visible[cell.ID] {
			continue
		}
		if e := u.fit(cell); e != nil {
			u.flash(e.Error())
			u.retry = time.Now().Add(time.Second)
		}
	}
	return nil
}

func (u *ui) fit(cell Pane) error {
	p := u.panes[cell.ID]
	if !u.readOnly && (p == nil || p.cols != cell.W || p.rows != cell.H) {
		if err := u.block(cell.ID, "resize", M{"columns": cell.W, "rows": cell.H, "cell_width_px": 8, "cell_height_px": 16}); err != nil {
			return err
		}
	}
	if p == nil {
		sock, nonce, err := u.open(u.sid, cell.ID)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithCancel(u.ctx)
		p = &paneStream{ctx: ctx, cancel: cancel, bid: cell.ID, sock: sock, mirror: terminal.NewMirror(), parser: newParser(nonce)}
		u.panes[p.bid] = p
		go p.read(u.chunks)
	}
	p.cols, p.rows = cell.W, cell.H
	return nil
}

func (u *ui) flash(msg string) {
	u.note = msg
	u.noteUntil = time.Now().Add(3 * time.Second)
	u.dirty = true
}

func (u *ui) draw() error {
	for id, p := range u.panes {
		if !p.dirty || !p.ready {
			continue
		}
		frame := p.mirror.Frame(p.scroll)
		p.scroll = min(p.scroll, frame.Scrollback)
		if p.scroll > 0 {
			frame.CursorVisible = false
		}
		u.frames[id] = frame
		p.dirty = false
	}
	u.dirty = false
	output := u.screen.RenderDiff(u.renderFrames(), u.status(), &u.display)
	if output != "" {
		_, err := u.tty.Write([]byte(output))
		return err
	}
	return nil
}

func (u *ui) loop() error {
	resize := make(chan os.Signal, 1)
	signal.Notify(resize, syscall.SIGWINCH)
	defer signal.Stop(resize)
	events := make(chan Input, 64)
	inputDone := make(chan error, 1)
	readCtx, stop := context.WithCancel(u.ctx)
	readerExited := false
	go func() { inputDone <- u.tty.ReadEvents(readCtx, events) }()
	defer func() {
		stop()
		if !readerExited {
			<-inputDone
		}
	}()
	tick := time.NewTicker(time.Second / 40)
	defer tick.Stop()
	minute := time.Now().Minute()
	for {
		select {
		case <-u.ctx.Done():
			return u.ctx.Err()
		case <-u.ended:
			return u.err
		case err := <-inputDone:
			readerExited = true
			return err
		case ev := <-events:
			if err := u.handle(ev); err != nil {
				if errors.Is(err, errDetach) {
					return err
				}
				u.flash(err.Error())
			}
		case data := <-u.chunks:
			p := data.source
			if u.panes[p.bid] != p {
				continue
			}
			e := data.err
			if e == nil {
				e = p.feed(data.data)
			}
			if e != nil {
				p.close()
				delete(u.panes, p.bid)
				delete(u.frames, p.bid)
				u.retry = time.Now().Add(350 * time.Millisecond)
				if data.err == nil {
					u.flash(e.Error())
				}
			}
			u.dirty = true
		case <-resize:
			u.display = Display{}
			if e := u.arrange(); e != nil {
				return e
			}
		case <-u.changed:
			if e := u.refresh(); e != nil {
				return e
			}
		case now := <-tick.C:
			if !u.retry.IsZero() && now.After(u.retry) {
				u.retry = time.Time{}
				if e := u.refresh(); e != nil {
					return e
				}
			}
			if u.note != "" && now.After(u.noteUntil) {
				u.note = ""
				u.dirty = true
			}
			if now.Minute() != minute {
				minute = now.Minute()
				u.dirty = true
			}
			if u.dirty {
				if e := u.draw(); e != nil {
					return e
				}
			}
		}
	}
}
