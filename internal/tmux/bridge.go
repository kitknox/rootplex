//go:build tmux

package tmux

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/kitknox/rootplex/internal/tui"
	"github.com/kitknox/rootplex/internal/wire"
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
	outputFlags                          map[int]paneFlow
	outputEvents                         []flowEvent
	rearmed                              map[string]bool
	streams                              map[string]*paneFeed
	output                               chan outputChunk
	attached                             map[string]bool
	measured                             map[string][2]int
	sizes                                map[string][2]int
	take                                 map[string]bool
	identity                             string
	refreshView                          chan struct{}
	switches                             chan tui.SessionChange
	captureCache                         map[string]captureScreen
	inputTail                            map[string]string
}

func (b *bridge) call(method string, payload M) (M, error) {
	return b.peer.Call(method, payload)
}
func (b *bridge) reload() error {
	b.applyResizes()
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
	b.gateway.mu.Lock()
	self := b.gateway.clients[b]
	b.gateway.mu.Unlock()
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
		b.setClientFields(s, self)
		s.Fields["socket_path"] = b.gateway.path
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
	reply, err := b.call("session.attach", M{"session_id": key})
	if err != nil {
		return err
	}
	b.identity = modelText(reply, "client_id")
	if b.control {
		g := b.gateway
		g.mu.Lock()
		if c, ok := g.clients[b]; ok {
			c.identity = b.identity
			g.clients[b] = c
		}
		g.mu.Unlock()
	}
	b.attached[key] = true
	return nil
}

func (b *bridge) checkAttach(s *Session) error {
	if s == nil {
		return errors.New("select a session to attach")
	}
	if b.client == nil {
		return nil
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
	return nil
}

func (b *bridge) attach(s *Session) error {
	if err := b.checkAttach(s); err != nil {
		return err
	}
	b.current = s
	b.register()
	for _, session := range b.sessions {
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
	if strings.Contains(template, "pane_pid") || strings.Contains(template, "pane_current_") || strings.Contains(template, "pane_tty") || strings.Contains(template, "pane_dead") {
		if meta, err := b.paneCall(p, "process", M{}); err == nil {
			child, _ := meta["child"].(M)
			fg, _ := meta["foreground"].(M)
			delete(p.Fields, "pane_pid")
			if pid, ok := child["pid"].(float64); ok {
				p.Fields["pane_pid"] = strconv.Itoa(int(pid))
			}
			p.Fields["pane_current_command"] = modelText(fg, "name")
			p.Fields["pane_current_path"] = modelText(fg, "cwd")
			p.Fields["pane_tty"] = modelText(child, "tty")
			p.Fields["pane_dead"] = formatBool(meta["last_exit"] != nil)
		}
	}
	var need bool
	for _, field := range []string{"cursor", "mouse_", "keypad_", "insert_flag", "origin_flag", "wrap_flag", "bracket_paste_flag", "alternate", "history_size", "pane_title", "pane_private_modes", "bracketed_paste", "pane_tabs", "scroll_region_", "#T"} {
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
	for name, value := range stream.mirror.ControlState(template) {
		switch {
		case name == "pane_title" && value == "":
			delete(p.Fields, name)
		case name == "pane_current_path":
			// A terminal's last OSC working directory can outlive its
			// foreground process. Prefer the live process path.
			if p.Fields[name] == "" && value != "" {
				p.Fields[name] = value
			}
		default:
			p.Fields[name] = value
		}
	}
}

func (b *bridge) canSize() bool {
	return !b.readOnly && b.options["ignore-size"] != "1"
}

func (b *bridge) requested(w *Window) bool {
	_, session := b.sizes[w.Session.Key]
	_, window := b.sizes[w.Key]
	return b.canSize() && (session || window)
}

func (b *bridge) sized(w *Window) bool {
	if !b.requested(w) {
		return false
	}
	// A different client may hold the PTY while our request is queued.
	// Its live grid wins until we explicitly resize or regain ownership.
	return !b.control || b.take[w.Key] || b.take[w.Session.Key] || w.Active == nil ||
		w.Active.owner == "" || w.Active.owner == b.identity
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
			delete(b.measured, w.Key)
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
	var claim, release []string
	for _, w := range b.current.Windows {
		requested := b.requested(w)
		take := b.take[w.Key] || b.take[w.Session.Key]
		for _, p := range w.Panes {
			if p.Key == modelText(b.client.Host, "block_id") {
				return errors.New("the attached session now contains its own client")
			}
			panes[p.Key] = p
			feed := b.streams[p.Key]
			if requested && (take || feed == nil || !feed.owned || feed.session != b.current.Key) {
				claim = append(claim, p.Key)
			} else if !requested && feed != nil && feed.owned && feed.session == b.current.Key {
				release = append(release, p.Key)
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
	if len(release) > 0 {
		if _, err := b.call("session.disown_block", M{"session_id": b.current.Key, "block_ids": release}); err != nil {
			return err
		}
	}
	if len(claim) > 0 {
		if _, err := b.call("session.own_block", M{"session_id": b.current.Key, "block_ids": claim, "mode": "take"}); err != nil {
			return err
		}
	}
	for key, p := range panes {
		feed := b.streams[key]
		owned := b.requested(p.Window)
		if b.sized(p.Window) && (feed == nil || !feed.owned || p.Width != feed.cols || p.Height != feed.rows || b.take[p.Window.Key] || b.take[b.current.Key]) {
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
	for _, w := range b.current.Windows {
		delete(b.take, w.Key)
	}
	delete(b.take, b.current.Key)
	return nil
}
func (b *bridge) stopStreams() {
	for _, f := range b.streams {
		f.close()
	}
	clear(b.streams)
}
