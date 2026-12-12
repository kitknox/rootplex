//go:build tmux

package tmux

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"rootplex/internal/tui"
	"rootplex/internal/wire"
)

// Only the command loop accesses the view and its streams. Each native
// invocation uses a separate downstream client, including in proxy mode.
type bridge struct {
	ctx                                  context.Context
	cancel                               context.CancelFunc
	gateway                              *Gateway
	peer                                 *tui.Peer
	client                               *Client
	sessions                             []*Session
	current                              *Session
	state                                *commandState
	width, height                        int
	tty, cwd                             string
	control, readOnly, detached, changed bool
	options, subscriptions               map[string]string
	outputFlags                          map[int]string
	streams                              map[string]*paneFeed
	output                               chan outputChunk
	attached                             map[string]bool
	measured                             map[string][2]int
	refreshView                          chan struct{}
	switches                             chan tui.SessionChange
	captureCache                         map[string]captureScreen
	inputTail                            map[string]string
}

func (b *bridge) call(method string, payload M) (M, error) {
	return b.peer.Call(method, payload)
}
func (b *bridge) reload() error {
	method := "session.list"
	params := M{}
	if b.attached == nil {
		b.attached = map[string]bool{}
		method = "session.attach_all"
		params["event_scope"] = "all"
	}
	resp, err := b.call(method, params)
	if err != nil {
		return err
	}
	var sessions []*Session
	counts := map[string]int{}
	for _, client := range b.clients() {
		counts[modelText(client, "session_id")]++
	}
	for _, info := range modelMaps(resp["sessions"]) {
		key := modelText(info, "session_id")
		view, err := b.call("session.view", M{"session_id": key})
		if err != nil {
			if tui.SessionGone(err) {
				continue
			}
			return err
		}
		width, height := b.dimensions(key)
		s := buildSession(info, view, &b.gateway.ids, width, height)
		b.inheritSize(s)
		s.Fields["session_attached"] = strconv.Itoa(counts[key])
		s.Fields["client_name"] = b.tty
		s.Fields["client_tty"] = b.tty
		s.Fields["client_readonly"] = formatBool(b.readOnly)
		s.Fields["client_pid"] = strconv.Itoa(b.client.PID)
		s.Fields["socket_path"] = b.gateway.path
		s.Fields["client_control_mode"] = formatBool(b.control)
		b.applySettings(s)
		sessions = append(sessions, s)
	}
	b.sessions = sessions
	if b.current != nil {
		b.current = b.sessionByKey(b.current.Key)
		if b.current == nil {
			b.detached = true
		}
	}
	b.changed = false
	return nil
}

// Enumerating windows uses the global event subscription. Only a client
// opening data streams needs to appear on the session's participant list.
func (b *bridge) join(key string) error {
	if b.attached[key] {
		return nil
	}
	if _, err := b.call("session.attach", M{"session_id": key}); err != nil {
		return err
	}
	b.attached[key] = true
	return nil
}

func (b *bridge) attach(s *Session) error {
	if s == nil {
		return errors.New("select a session to attach")
	}
	if modelText(b.client.Host, "block_id") == "" && s.Key != "" && s.Key == modelText(b.client.Host, "session_id") {
		return errors.New("attach would display its own terminal")
	}
	for _, w := range s.Windows {
		for _, p := range w.Panes {
			if p.Key == modelText(b.client.Host, "block_id") {
				return errors.New("this session contains the client terminal")
			}
		}
	}
	b.current = s
	b.register()
	for _, session := range b.sessions {
		session.Fields["client_name"] = b.tty
		session.Fields["client_tty"] = b.tty
		session.Fields["client_readonly"] = formatBool(b.readOnly)
		b.applySettings(session)
	}
	return nil
}
func (b *bridge) resize(cols, rows int) error {
	b.width, b.height = cols, rows
	if err := b.reload(); err != nil {
		return err
	}
	if b.current != nil {
		b.register()
	} else {
		b.gateway.changed(b)
	}
	return nil
}
func (b *bridge) paneCall(p *Pane, method string, args M) (M, error) {
	return b.call(wire.Terminal+"."+method, M{"session_id": p.Window.Session.Key, "block_id": p.Key, "args": args})
}

func (b *bridge) enrich(p *Pane, template string) {
	if p == nil {
		return
	}
	if strings.Contains(template, "pane_pid") || strings.Contains(template, "pane_current_") || strings.Contains(template, "pane_tty") || strings.Contains(template, "pane_dead") || strings.Contains(template, "#T") {
		if meta, err := b.paneCall(p, "process", M{}); err == nil {
			child, _ := meta["child"].(M)
			fg, _ := meta["foreground"].(M)
			if pid, ok := child["pid"].(float64); ok {
				p.Fields["pane_pid"] = strconv.Itoa(int(pid))
			}
			p.Fields["pane_current_command"] = modelText(fg, "name")
			p.Fields["pane_current_path"] = modelText(fg, "cwd")
			p.Fields["pane_tty"] = modelText(child, "tty")
			if meta["last_exit"] != nil {
				p.Fields["pane_dead"] = "1"
			}
		}
	}
	var need bool
	for _, field := range []string{"cursor", "mouse_", "keypad_", "insert_flag", "origin_flag", "wrap_flag", "bracket_paste_flag", "alternate", "history_size", "pane_title", "pane_private_modes", "bracketed_paste", "#T"} {
		if strings.Contains(template, field) {
			need = true
			break
		}
	}
	if !need {
		return
	}
	stream := b.streams[p.Key]
	if stream == nil {
		var err error
		stream, _, err = b.openFeed(p)
		if err != nil {
			return
		}
		defer stream.close()
	}
	for name, value := range stream.mirror.ControlState() {
		if value != "" {
			p.Fields[name] = value
		}
	}
}

func (b *bridge) sized(w *Window) bool {
	b.state.mu.Lock()
	defer b.state.mu.Unlock()
	_, session := b.state.sizes[w.Session.Key]
	_, window := b.state.sizes[w.Key]
	return session || window
}

// A viewer may enable flow control before it has a display size. Infer
// the original canvas from existing terminal grids and divider cells,
// without imposing the fallback grid on an already running application.
func (b *bridge) inheritSize(s *Session) {
	if b.measured == nil {
		b.measured = make(map[string][2]int)
	}
	for _, w := range s.Windows {
		if b.sized(w) {
			continue
		}
		size, ok := b.measured[w.Key]
		if !ok {
			root := w.root
			if w.Zoomed {
				root = w.ZoomPane.cell
			}
			x, y := b.measure(root)
			if !validSize(x, y) {
				continue
			}
			size = [2]int{x, y}
			b.measured[w.Key] = size
		}
		w.setDimensions(size[0], size[1])
		if w == s.Active {
			s.Width, s.Height = w.Width, w.Height
		}
	}
}

func (b *bridge) measure(cell *layoutCell) (int, int) {
	if cell == nil {
		return 0, 0
	}
	if cell.pane != nil {
		data, err := b.paneCall(cell.pane, "size", M{})
		if err != nil {
			return 0, 0
		}
		x, _ := data["columns"].(float64)
		y, _ := data["rows"].(float64)
		return int(x), int(y)
	}
	x, y := b.measure(cell.before)
	u, v := b.measure(cell.after)
	if !validSize(x, y) || !validSize(u, v) {
		return 0, 0
	}
	if cell.vertical {
		return max(x, u), y + v + 1
	}
	return x + u + 1, max(y, v)
}

func (b *bridge) syncStreams() error {
	if !b.control || b.current == nil || b.detached {
		return nil
	}
	if err := b.join(b.current.Key); err != nil {
		return err
	}
	panes := make(map[string]*Pane)
	var claim []string
	for _, w := range b.current.Windows {
		sized := b.sized(w)
		for _, p := range w.Panes {
			if p.Key == modelText(b.client.Host, "block_id") {
				return errors.New("the attached session now contains its own client")
			}
			panes[p.Key] = p
			if feed := b.streams[p.Key]; sized && (feed == nil || !feed.owned || feed.session != b.current.Key) {
				claim = append(claim, p.Key)
			}
		}
	}
	for key, f := range b.streams {
		if panes[key] == nil || f.session != b.current.Key {
			delete(b.streams, key)
			f.close()
		}
	}
	for sid := range b.attached {
		if sid != b.current.Key {
			_, _ = b.call("session.detach", M{"session_id": sid})
			delete(b.attached, sid)
		}
	}
	if !b.readOnly && len(claim) > 0 {
		if _, err := b.call("session.own_block", M{"session_id": b.current.Key, "block_ids": claim, "mode": "take"}); err != nil {
			return err
		}
	}
	for key, p := range panes {
		feed := b.streams[key]
		owned := !b.readOnly && b.sized(p.Window)
		if owned && (feed == nil || !feed.owned || p.Width != feed.cols || p.Height != feed.rows) {
			if _, err := b.paneCall(p, "resize", M{"columns": p.Width, "rows": p.Height, "cell_width_px": 8, "cell_height_px": 16}); err != nil {
				return fmt.Errorf("resizing pane %d: %w", p.ID, err)
			}
		}
		if feed == nil {
			var rest []byte
			var err error
			feed, rest, err = b.openFeed(p)
			if err != nil {
				return err
			}
			b.streams[key] = feed
			go feed.run(b.output, rest)
		}
		feed.cols, feed.rows = p.Width, p.Height
		feed.owned = owned
	}
	return nil
}
func (b *bridge) stopStreams() {
	for _, f := range b.streams {
		f.close()
	}
	clear(b.streams)
}
