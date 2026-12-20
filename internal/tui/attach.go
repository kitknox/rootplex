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

	"github.com/kitknox/rootplex/internal/terminal"
	"github.com/kitknox/rootplex/internal/wire"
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
	paintedScroll      int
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
	revision int
	*channel
	terminalEvents
	tty                          *TTY
	readOnly                     bool
	host                         M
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
	selection                    *selection
	mode, entry                  string
	choice                       int
	options                      []M
	buffer                       string
	copyRow, copyStart           int
}

// SessionChange lets the terminal loop serialize an external selection
// with keyboard input and report the result after the layout is ready.
type SessionChange struct {
	ID     string
	Result chan<- error
}

type terminalEvents struct {
	openTerminal func() (*TTY, error)
	activity     func()
	resize       <-chan os.Signal
	joined       func(string, string)
	switches     <-chan SessionChange
}

// Run owns the control connection after target selection. All state changes
// and native terminal updates run on the UI loop.
func Run(control *ws.Conn, sid string, timeout time.Duration, readOnly bool, dial dialFunc, host M, revision int) (err error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGQUIT)
	defer stop()
	resize := make(chan os.Signal, 1)
	signal.Notify(resize, syscall.SIGWINCH)
	defer signal.Stop(resize)
	return runUI(ctx, control, sid, timeout, readOnly, dial, host, revision, terminalEvents{openTerminal: OpenTTY, resize: resize})
}

func runUI(ctx context.Context, control *ws.Conn, sid string, timeout time.Duration, readOnly bool, dial dialFunc, host M, revision int, events terminalEvents) (err error) {
	c := newChannel(ctx, control, dial, timeout)
	defer control.Close(ws.StatusNormalClosure, "")
	u := &ui{revision: revision,
		channel: c, terminalEvents: events, host: host, readOnly: readOnly,
		panes: map[string]*paneStream{}, frames: map[string]terminal.Frame{}, chunks: make(chan chunk, 64),
	}
	if err = u.joinSession(sid); err != nil {
		return err
	}
	tty, err := events.openTerminal()
	if err != nil {
		return err
	}
	defer func() {
		if e := tty.Close(); err == nil {
			err = e
		}
	}()
	u.tty = tty
	defer u.dropAll()
	if err = u.arrange(); err != nil {
		return err
	}
	err = u.loop()
	if errors.Is(err, errDetach) || ctx.Err() != nil {
		return nil
	}
	return err
}

func (u *ui) dropAll() {
	u.cancelDrag()
	for _, p := range u.panes {
		p.close()
	}
	clear(u.panes)
	clear(u.frames)
}

// Drawing our own controlling PTY feeds every repaint back into the next
// frame. Match the actual pane, since windows can move between sessions.
func (u *ui) containsHost(sid string, view M) bool {
	id := text(u.host, "block_id")
	if id == "" {
		return sid != "" && sid == text(u.host, "session_id")
	}
	for _, win := range values(view["windows"]) {
		for _, layer := range values(lookup(win)["layers"]) {
			if treeHas(lookup(lookup(layer)["layout"]), id) {
				return true
			}
		}
	}
	return false
}

var errSelfAttach = errors.New("this session contains the current terminal. Run attach from another session or an outside terminal")

func (u *ui) joinSession(sid string) error {
	r, e := u.call("session.attach", M{"session_id": sid})
	if e != nil {
		return e
	}
	view := lookup(r["view"])
	if u.containsHost(sid, view) {
		if u.sid != sid {
			u.call("session.detach", M{"session_id": sid})
		}
		return errSelfAttach
	}
	if u.sid != "" && u.sid != sid {
		u.dropAll()
		u.call("session.detach", M{"session_id": u.sid})
		u.previousWindow = ""
		u.previousPane = ""
	}
	u.sid, u.view = sid, view
	if u.joined != nil {
		u.joined(sid, text(view, "label"))
	}
	return nil
}

func (u *ui) refresh() error {
	v, err := u.call("session.view", M{"session_id": u.sid})
	if err != nil {
		return err
	}
	if u.containsHost(u.sid, v) {
		return errSelfAttach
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
	if sel := u.selection; sel != nil {
		cell, ok := s.PaneAt(sel.X, sel.Y)
		if !ok || cell.ID != sel.ID || cell.Rect != sel.Rect || old.Focused != s.Focused {
			u.selection = nil
		}
	}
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

func (u *ui) updateFrame(p *paneStream) {
	if !p.dirty || !p.ready {
		return
	}
	// Ghostty anchors a scrolled viewport when new output arrives. Apply
	// pending wheel steps relative to that position, including in copy mode.
	if p.paintedScroll > 0 {
		delta := p.mirror.Scroll() - p.paintedScroll
		if p.scroll > 0 {
			p.scroll = max(0, p.scroll+delta)
		}
		if u.mode == "copy" && p.bid == u.screen.Focused && u.copyStart != noMark {
			u.copyStart -= delta
		}
	}
	frame := p.mirror.Frame(p.scroll)
	p.scroll = min(p.scroll, frame.Scrollback)
	p.paintedScroll = p.scroll
	u.frames[p.bid] = frame
	p.dirty = false
}

func (u *ui) draw() error {
	for id, p := range u.panes {
		// Keep receiving output but hold the rows under the pointer still.
		if u.selection == nil || u.selection.ID != id {
			u.updateFrame(p)
		}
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
			if u.activity != nil {
				u.activity()
			}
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
				if u.selection != nil && u.selection.ID == p.bid {
					u.selection = nil
				}
				p.close()
				delete(u.panes, p.bid)
				delete(u.frames, p.bid)
				u.retry = time.Now().Add(350 * time.Millisecond)
				if data.err == nil {
					u.flash(e.Error())
				}
			}
			u.dirty = true
		case <-u.resize:
			u.cancelDrag()
			u.display = Display{}
			if e := u.arrange(); e != nil {
				return e
			}
		case request := <-u.switches:
			err := u.joinSession(request.ID)
			if err == nil {
				u.leaveMode()
				err = u.arrange()
			}
			request.Result <- err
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
