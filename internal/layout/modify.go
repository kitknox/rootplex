package layout

import (
	"maps"
	"slices"
)

func (m *Model) modify(client string, s *Session, method string, a obj) (obj, bool, error) {
	wid, bid := str(a, "window_id"), str(a, "block_id")
	w := s.Window(wid)
	r := obj{}
	switch method {
	case "session.focus_next_pane", "session.focus_previous_pane", "session.focus_next_window", "session.focus_previous_window", "session.focus_direction":
		changed, err := s.step(method, a, m.history[m.principal(client)])
		return r, changed, err
	case "session.focus_block":
		win, l := s.find(bid)
		if win == nil || s.Blocks[bid] == nil {
			return nil, false, missing("block")
		}
		return r, s.focus(win, l, bid), nil
	case "session.focus_window":
		if wid == "" || w == nil {
			return nil, false, missing("window")
		}
		changed := s.Active != wid
		s.Active = wid
		return r, changed, nil
	case "session.zoom_block":
		if wid != "" && bid != "" {
			return nil, false, invalid("choose either block or window")
		}
		byID := bid != ""
		if !byID && wid == "" && w == nil {
			return nil, false, conflict("There is no active window to zoom")
		}
		if !byID && w != nil {
			bid = w.Focused
		}
		win, l := s.find(bid)
		if win == nil || s.Blocks[bid] == nil {
			return nil, false, missing("block")
		}
		if byID {
			old := s.current()
			if s.focus(win, l, bid) {
				m.publish(client, s, old)
			}
		}
		changed := false
		zoom := flag(a, "zoom", win.Zoomed != bid)
		if zoom && win.Zoomed != bid {
			changed = true
			win.Zoomed = bid
			if l.Kind == "tiled" {
				win.TiledZoomed = bid
			}
		} else if !zoom {
			if win.Zoomed == bid {
				win.Zoomed = ""
				changed = true
			}
			if win.TiledZoomed == bid {
				win.TiledZoomed = ""
				changed = true
			}
		}
		if changed {
			m.changed(s)
		}
		return obj{"block_id": bid, "zoomed": zoom}, false, nil
	case "session.set_label", "session.set_window_label", "session.set_block_label":
		field, def, name := &s.Label, s.DefaultLabel, "session_label_changed"
		event := obj{}
		visible := true
		switch method {
		case "session.set_window_label":
			if w == nil || wid == "" {
				return nil, false, missing("window")
			}
			field, def, name = &w.Label, "Window "+short(w.ID, 8), "window_label_changed"
			event["window_id"] = wid
		case "session.set_block_label":
			b := s.Blocks[bid]
			if b == nil {
				return nil, false, missing("block")
			}
			field, def, name = &b.Label, "Block "+short(bid, 8), "block_label_changed"
			event["block_id"] = bid
			visible = s.WindowID(bid) != ""
		}
		value, e := label(a, "label", def)
		if e != nil {
			return nil, false, e
		}
		if *field == value {
			return r, false, nil
		}
		*field = value
		event["label"] = value
		if method != "session.set_block_label" {
			m.emit(s.ID, name, event)
		}
		return r, visible, nil
	case "session.move_window", "session.transfer_window":
		if wid == "" || w == nil {
			return nil, false, missing("window")
		}
		dest := s
		if method == "session.transfer_window" {
			dest = m.Session(str(a, "to_session_id"))
			if dest == nil {
				return nil, false, missing("session")
			}
			if dest == s {
				return nil, false, invalid("destination must be another session")
			}
			if over(m.MaxWindows, len(dest.Windows)+1) {
				return nil, false, conflict("window limit reached")
			}
		}
		var before *Window
		if id := str(a, "before_window_id"); id != "" {
			before = dest.Window(id)
			if before == nil {
				return nil, false, missing("window")
			}
		}
		if dest == s {
			return r, reorder(s.Windows, w, before), nil
		}
		old, source := dest.current(), s.current()
		m.removeWindow(s, w)
		m.restoreFocus(client, s, source)
		m.publish(client, s, source)
		dest.Windows = append(dest.Windows, w)
		reorder(dest.Windows, w, before)
		if dest.Active == "" || flag(a, "focus", false) {
			dest.Active = w.ID
		}
		for _, id := range w.blocks() {
			b := s.Blocks[id]
			if m.Invalidate != nil {
				m.Invalidate(b)
			}
			delete(s.Blocks, id)
			dest.Blocks[id] = b
			b.SessionID = dest.ID
			b.claims = nil
			b.restoreOwner = ""
			b.Owner = ""
			m.emit(s.ID, "block_closed", b.lifecycle("request"))
			m.emit(dest.ID, "block_created", b.lifecycle(""))
			if m.Attached == nil || m.Attached(client, dest.ID) {
				m.assign(b, client, "create")
			} else if m.Owner != nil {
				m.Owner(b)
			}
		}
		m.emit(dest.ID, "window_created", obj{"window_id": wid, "label": w.Label})
		m.publish(client, dest, old)
		r["to_revision"] = dest.Revision
		return r, false, nil
	case "session.resize_pane":
		before, after := str(a, "before_block_id"), str(a, "after_block_id")
		_, l := s.find(before)
		if l == nil || s.Blocks[before] == nil || s.Blocks[after] == nil {
			return nil, false, missing("block")
		}
		n := l.Root.border(before, after)
		if n == nil || n.Direction != str(a, "direction") {
			return nil, false, invalid("no matching border")
		}
		ratio := number(a["ratio"])
		if !(ratio > 0 && ratio < 1) {
			return nil, false, invalid("invalid ratio")
		}
		if ratio == n.Ratio {
			return r, false, nil
		}
		n.Ratio = ratio
	case "session.swap_blocks":
		other := str(a, "other_block_id")
		if s.Blocks[bid] == nil || s.Blocks[other] == nil {
			return nil, false, missing("block")
		}
		if other == bid {
			return nil, false, invalid("Swapping panes requires two different blocks")
		}
		w1, l1 := s.find(bid)
		w2, l2 := s.find(other)
		if l1 == nil || l2 == nil {
			return nil, false, missing("placed block")
		}
		active := s.current().block
		n1, n2 := l1.Root.find(bid), l2.Root.find(other)
		n1.ID, n2.ID = other, bid
		if w1 != w2 {
			if w1.Focused == bid {
				w1.Focused = other
			}
			if w2.Focused == other {
				w2.Focused = bid
			}
		}
		w1.repairFocus()
		if w1 != w2 {
			w2.repairFocus()
		}
		if active == bid {
			s.focus(w2, l2, bid)
		} else if active == other {
			s.focus(w1, l1, other)
		}
	case "session.move_block":
		anchor := str(a, "anchor_block_id")
		if bid == anchor {
			return nil, false, invalid("cannot split beside self")
		}
		dst, layer := s.find(anchor)
		if dst == nil || s.Blocks[anchor] == nil || s.Blocks[bid] == nil {
			return nil, false, missing("block")
		}
		src, from := s.find(bid)
		if src != dst && over(m.MaxPanes, len(dst.blocks())+1) {
			return nil, false, conflict("pane limit reached")
		}
		args := maps.Clone(a)
		if args["direction"] == nil {
			args["direction"] = "horizontal"
		}
		if args["side"] == nil {
			args["side"] = "after"
		}
		divider, err := split(args, true)
		if err != nil {
			return nil, false, err
		}
		focused := src != nil && src.Focused == bid
		keepTiled := src == dst && from.Kind == "tiled" && layer.Kind == "tiled" && src.TiledZoomed == bid
		keepFloating := focused && from.Kind == "floating" && layer.Kind == "floating" && src.Zoomed == bid
		if src != nil {
			put(r, "removed_split_id", m.detach(client, s, src, from, bid))
		}
		layer.Root.find(anchor).insert(divider, &Node{ID: bid}, str(args, "side"))
		if keepTiled {
			dst.TiledZoomed = bid
		}
		if focused {
			s.focus(dst, layer, bid)
			if keepFloating || keepTiled {
				dst.Zoomed = bid
			}
		}
		r["created_split_id"] = divider.ID
	case "session.float_block":
		win, l := s.find(bid)
		if win == nil || s.Blocks[bid] == nil {
			return nil, false, missing("block")
		}
		if l.Kind != "tiled" {
			return nil, false, invalid("Only a tiled pane can be floated")
		}
		box, e := bounds(a["bounds"])
		if e != nil {
			return nil, false, e
		}
		l.Root, _ = l.Root.detach(bid)
		fl := &Layer{ID: id("layer"), Kind: "floating", Bounds: box, Root: &Node{ID: bid}, Focused: bid}
		win.Layers = append(win.Layers, fl)
		win.repairFocus()
		r["layer_id"] = fl.ID
	case "session.resize_layer", "session.set_layer_state", "session.lower_layer", "session.raise_layer":
		win, l := s.layer(str(a, "layer_id"))
		if l == nil {
			return nil, false, missing("layer")
		}
		if l.Kind != "floating" {
			return nil, false, invalid("expected floating layer")
		}
		switch method {
		case "session.resize_layer":
			box, e := bounds(a["bounds"])
			if e != nil {
				return nil, false, e
			}
			if l.Bounds == box && l.simulatorBlock == "" {
				return r, false, nil
			}
			l.simulatorBlock, l.simulatorAspect = "", 0
			l.Bounds = box
		case "session.set_layer_state":
			state, focus := str(a, "state"), flag(a, "focus", false)
			if state != "minimized" && state != "normal" || state == "minimized" && focus {
				return nil, false, invalid("invalid layer state or focus")
			}
			if focus {
				raised := reorder(win.Layers, l, nil)
				return r, s.focus(win, l, l.Focused) || raised, nil
			}
			minimized := state == "minimized"
			if l.Minimized == minimized {
				return r, false, nil
			}
			if minimized && !slices.ContainsFunc(win.Layers, func(other *Layer) bool {
				return other != l && !other.Minimized && other.Root != nil
			}) {
				return nil, false, invalid("A window must keep at least one visible pane")
			}
			l.Minimized = minimized
			old := s.current()
			win.repairFocus()
			m.restoreFocus(client, s, old)
		default:
			var before *Layer
			floating := win.Layers[1:]
			if relative := str(a, "relative_layer_id"); relative != "" {
				idx := slices.IndexFunc(floating, func(f *Layer) bool { return f.ID == relative })
				if idx < 0 {
					return nil, false, missing("relative layer")
				}
				if floating[idx] == l {
					return r, false, nil
				}
				if method == "session.raise_layer" {
					idx++
				}
				if idx < len(floating) {
					before = floating[idx]
				}
			} else if method == "session.lower_layer" {
				before = floating[0]
			}
			return r, reorder(floating, l, before), nil
		}
	default:
		return nil, false, &Error{"method_not_found", "unknown method " + method, 404}
	}
	return r, true, nil
}

func (m *Model) removeWindow(s *Session, w *Window) {
	i := slices.Index(s.Windows, w)
	s.Windows = slices.Delete(s.Windows, i, i+1)
	if s.Active == w.ID {
		s.Active = ""
		if len(s.Windows) > 0 {
			s.Active = s.Windows[min(i, len(s.Windows)-1)].ID
		}
	}
	m.emit(s.ID, "window_closed", obj{"window_id": w.ID})
}

func (m *Model) detach(client string, s *Session, w *Window, l *Layer, bid string) string {
	old := s.current()
	var neighbor string
	if old.block == bid {
		ids := l.Root.blocks()
		if i := slices.Index(ids, bid); i > 0 {
			neighbor = ids[i-1]
		} else if len(ids) > 1 {
			neighbor = ids[1]
		}
	}
	var removed string
	l.Root, removed = l.Root.detach(bid)
	if l.Root == nil && l.Kind == "floating" {
		i := slices.Index(w.Layers, l)
		w.Layers = slices.Delete(w.Layers, i, i+1)
	}
	if len(w.blocks()) == 0 {
		m.removeWindow(s, w)
	} else {
		w.repairFocus()
	}
	if !m.restoreFocus(client, s, old) && neighbor != "" {
		s.focus(w, l, neighbor)
	}
	return removed
}
