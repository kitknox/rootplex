package layout

import (
	"iter"
	"maps"
	"slices"
	"time"
)

// An undo record retains only the closed resources and placement information.
// Restoring it must not roll back unrelated changes to the rest of the tree.
type closure struct {
	client, method string
	expires        time.Time
	session        *Session
	window         *Window
	layer          *Layer
	blocks         []*Block
	position       int
	divider        *Node
	anchor, side   string
}

// RetainedBlocks includes every block that can still require its creator,
// including detached blocks and resources reserved for undo.
func (m *Model) RetainedBlocks() iter.Seq[*Block] {
	return func(yield func(*Block) bool) {
		for _, s := range m.Sessions {
			for _, b := range s.Blocks {
				if !yield(b) {
					return
				}
			}
		}
		for _, h := range m.closed {
			for _, b := range h.blocks {
				if !yield(b) {
					return
				}
			}
		}
	}
}

func (m *Model) hold(h closure, a obj) {
	for _, b := range h.blocks {
		if m.Invalidate != nil {
			m.Invalidate(b)
		}
	}
	h.expires = time.Now().Add(holdDuration(a))
	m.closed = append(m.closed, h)
}

func (m *Model) freeHeld(h closure) {
	for _, b := range h.blocks {
		m.release(b)
		if m.Session(h.session.ID) != nil {
			m.emit(h.session.ID, "block_closed", b.lifecycle("request"))
		}
	}
}

func (m *Model) Expire() {
	now := time.Now()
	m.closed = slices.DeleteFunc(m.closed, func(h closure) bool {
		if now.Before(h.expires) {
			return false
		}
		m.freeHeld(h)
		return true
	})
	for k, v := range m.retries {
		if !now.Before(v.expires) {
			delete(m.retries, k)
		}
	}
}

func holdDuration(a obj) time.Duration {
	if seconds, ok := a["undoable_for_secs"]; ok {
		return time.Duration(min(600, max(0, number(seconds)))) * time.Second
	}
	if flag(a, "undoable", false) {
		return time.Minute
	}
	return 0
}

func (m *Model) undoable(client string, s *Session, a obj) bool {
	return client != "" && holdDuration(a) > 0 && (m.Attached == nil || m.Attached(client, s.ID))
}

func (m *Model) destroy(client string, s *Session, a obj) (obj, error) {
	idx := slices.Index(m.Sessions, s)
	held := len(s.Windows) > 0 && m.undoable(client, s, a)
	if held {
		blocks := slices.Collect(maps.Values(s.Blocks))
		changed := false
		for _, b := range blocks {
			changed = changed || b.Owner != ""
			b.claims = nil
			b.restoreOwner = ""
			m.setOwner(b, "", "disconnect")
		}
		if changed {
			m.changed(s)
		}
		m.hold(closure{client: client, method: "session.destroy", session: s, position: idx, blocks: blocks}, a)
	}
	if m.SessionClosing != nil {
		m.SessionClosing(s.ID)
	}
	if !held {
		// Removing each placed block advances the revision. Coalesce the
		// final view notification before announcing individual closures.
		if len(s.Windows) > 0 {
			for _, w := range s.Windows {
				s.Revision += len(w.blocks())
			}
			s.Windows, s.Active = nil, ""
			m.emit(s.ID, "session_view_changed", obj{"revision": s.Revision})
		}
		for _, b := range s.Blocks {
			m.emit(s.ID, "block_closed", b.lifecycle("session"))
			m.release(b)
		}
		m.closed = slices.DeleteFunc(m.closed, func(h closure) bool {
			if h.session != s {
				return false
			}
			for _, b := range h.blocks {
				m.release(b)
			}
			return true
		})
	}
	m.Sessions = slices.Delete(m.Sessions, idx, idx+1)
	m.emit("", "session_destroyed", obj{"session_id": s.ID})
	return obj{}, nil
}

func (m *Model) remove(client string, s *Session, method string, a obj) (obj, bool, error) {
	r := obj{}
	wid, bid := str(a, "window_id"), str(a, "block_id")
	w := s.Window(wid)
	var l *Layer
	var ids []string
	switch method {
	case "session.close_window":
		if w == nil && wid == "" {
			return nil, false, conflict("There is no active window to close")
		}
		if w == nil {
			return nil, false, missing("window")
		}
		ids = w.blocks()
	case "session.close_layer":
		w, l = s.layer(str(a, "layer_id"))
		if w == nil {
			return nil, false, missing("layer")
		}
		if l.Kind != "floating" {
			return nil, false, invalid("expected floating layer")
		}
		ids = l.Root.blocks()
	case "block.close", "session.detach_block":
		if method == "block.close" {
			if bid != "" && wid != "" {
				return nil, false, invalid("choose either block or window")
			}
			if wid != "" && w != nil {
				bid = w.Focused
			}
			if wid == "" && bid == "" {
				return nil, false, invalid("block_id or window_id required")
			}
			r["block_id"] = bid
		}
		if s.Blocks[bid] == nil {
			return nil, false, missing("block")
		}
		w, l = s.find(bid)
		if method == "session.detach_block" {
			if w != nil {
				m.detach(client, s, w, l, bid)
			}
			return r, w != nil, nil
		}
		if w != nil && flag(a, "keep_last", false) && len(w.blocks()) == 1 {
			return nil, false, invalid("Cannot remove the final pane while keep_last is enabled")
		}
		ids = []string{bid}
	}
	hold := w != nil && method != "session.close_layer" && m.undoable(client, s, a)
	h := closure{client: client, method: method, session: s, window: w, layer: l}
	if hold {
		h.position = slices.Index(s.Windows, w)
		if method == "block.close" && len(w.blocks()) == 1 {
			method = "session.close_window"
			h.method = method
		}
		if method == "block.close" {
			l.Root.walk(func(n *Node) {
				if n.Before == nil {
					return
				}
				if n.Before.ID == bid || n.After.ID == bid {
					h.divider = &Node{ID: n.ID, Ratio: n.Ratio, Direction: n.Direction}
					h.anchor, h.side = n.Before.ID, "after"
					if n.Before.ID == bid {
						h.anchor, h.side = n.After.ID, "before"
					}
				}
			})
			if h.divider == nil {
				saved := *l
				h.layer = &saved
				h.position = slices.Index(w.Layers, l)
			}
		}
	}
	reason := "request"
	if a["process_exit"] == true {
		reason = "exit"
	}
	var closed []obj
	for _, id := range ids {
		b := s.Blocks[id]
		if hold {
			b.claims = nil
			b.restoreOwner = ""
			b.Owner = ""
			if m.Owner != nil {
				m.Owner(b)
			}
			h.blocks = append(h.blocks, b)
		} else {
			closed = append(closed, b.lifecycle(reason))
			m.release(b)
		}
		delete(s.Blocks, id)

	}
	old := s.current()
	if hold {
		m.hold(h, a)
	}
	switch method {
	case "session.close_window":
		m.removeWindow(s, w)
		m.restoreFocus(client, s, old)
	case "session.close_layer":
		i := slices.Index(w.Layers, l)
		w.Layers = slices.Delete(w.Layers, i, i+1)
		if len(w.blocks()) == 0 {
			m.removeWindow(s, w)
		} else {
			w.repairFocus()
		}
		m.restoreFocus(client, s, old)
	case "block.close":
		if w != nil {
			m.detach(client, s, w, l, bid)
		}
	}
	if w != nil {
		m.publish(client, s, old)
	}
	for _, fields := range closed {
		m.emit(s.ID, "block_closed", fields)
	}
	return r, false, nil
}

func (m *Model) undo(client string) (obj, error) {
	m.Expire()
	for i := len(m.closed) - 1; i >= 0; i-- {
		h := m.closed[i]
		if h.client != client {
			continue
		}
		s, w := h.session, h.window
		if h.method != "session.destroy" && m.Session(s.ID) != s {
			continue
		}
		// A later edit may have removed the pane's former window, layer
		// or sibling. Recover the live block in its own window in that case.
		var anchor *Node
		if h.method == "block.close" {
			if h.divider != nil {
				if win, layer := s.layer(h.layer.ID); win == w {
					anchor = layer.Root.find(h.anchor)
				}
			}
			if s.Window(w.ID) != w || h.divider != nil && anchor == nil {
				bid, wid := h.blocks[0].ID, id("window")
				layer := &Layer{ID: id("layer"), Kind: "tiled", Bounds: Rect{0, 0, 1, 1}, Focused: bid, Root: &Node{ID: bid}}
				w = &Window{ID: wid, Label: "Window " + short(wid, 8), Focused: bid, Layers: []*Layer{layer}}
				h.method = "session.close_window"
				h.position = len(s.Windows)
			}
		}
		old := s.current()
		switch h.method {
		case "session.destroy":
			if over(m.MaxSessions, len(m.Sessions)+1) {
				return nil, conflict("session limit reached")
			}
			pos := min(h.position, len(m.Sessions))
			m.Sessions = slices.Insert(m.Sessions, pos, s)
			m.emit("", "session_created", obj{"session": s.Summary()})
			if pos+1 < len(m.Sessions) {
				m.emit("", "session_moved", obj{"session_id": s.ID, "before_session_id": m.Sessions[pos+1].ID})
			}
		case "session.close_window":
			if over(m.MaxWindows, len(s.Windows)+1) {
				return nil, conflict("window limit reached")
			}
			s.Windows = slices.Insert(s.Windows, min(h.position, len(s.Windows)), w)
			s.Active = w.ID
			m.emit(s.ID, "window_created", obj{"window_id": w.ID, "label": w.Label})
		case "block.close":
			if over(m.MaxPanes, len(w.blocks())+1) {
				return nil, conflict("pane limit reached")
			}
			bid := h.blocks[0].ID
			l := h.layer
			if _, existing := s.layer(l.ID); existing != nil {
				l = existing
			}
			if anchor != nil {
				anchor.insert(h.divider, &Node{ID: bid}, h.side)
			} else if l.Kind == "tiled" {
				l = w.Layers[0]
				if l.Root == nil {
					l.Root = &Node{ID: bid}
				} else {
					l.Root.insert(&Node{ID: id("split"), Direction: "horizontal", Ratio: .5}, &Node{ID: bid}, "after")
				}
			} else {
				l.Root = &Node{ID: bid}
				w.Layers = slices.Insert(w.Layers, min(max(h.position, 1), len(w.Layers)), l)
			}
			s.focus(w, l, bid)
		}
		if h.method != "session.destroy" {
			for _, b := range h.blocks {
				s.Blocks[b.ID] = b
			}
		}
		m.closed = slices.Delete(m.closed, i, i+1)
		if h.method != "session.destroy" {
			m.publish(client, s, old)
			for _, b := range h.blocks {
				m.assign(b, client, "take")
			}
			m.changed(s)
		}
		r := s.current()
		result := obj{"session_id": s.ID}
		put(result, "window_id", r.window)
		put(result, "block_id", r.block)
		return result, nil
	}
	return nil, &Error{"not_found", "nothing to undo", 404}
}
