package layout

import (
	"math"
	"slices"
	"strings"
)

type focus struct {
	session, window, block string
	cursor                 int
}

func (s *Session) current() focus {
	f := focus{session: s.ID, window: s.Active}
	if w := s.Window(""); w != nil {
		f.block = w.Focused
	}
	return f
}

func (m *Model) publish(client string, s *Session, old focus) {
	next := s.current()
	if old.window != next.window {
		p := obj{}
		put(p, "window_id", s.Active)
		m.emit(s.ID, "active_window_changed", p)
	}
	if old != next {
		m.remember(client, next)
	}
	m.changed(s)
}

// Prefer a previously visited pane in the same window. Only consider
// other windows when the entire active window disappeared.
func (m *Model) restoreFocus(client string, s *Session, old focus) bool {
	if old == s.current() || s.Active == "" {
		return false
	}
	sameWindow := old.window == s.Active
	for _, f := range slices.Backward(m.history[m.principal(client)]) {
		if f.session != s.ID || sameWindow && f.window != old.window {
			continue
		}
		w := s.Window(f.window)
		if w == nil {
			continue
		}
		if !sameWindow {
			s.Active = w.ID
			return true
		}
		for _, l := range w.Layers {
			if !l.Minimized && l.Root.find(f.block) != nil {
				s.focus(w, l, f.block)
				return true
			}
		}
	}
	return false
}

func (m *Model) remember(client string, f focus) {
	if client == "" || f.block == "" {
		return
	}
	principal := m.principal(client)
	if m.history == nil {
		m.history = make(map[string][]focus)
	}
	h := m.history[principal]
	if len(h) > 0 && h[len(h)-1].block == f.block {
		return
	}
	m.serial++
	f.cursor = m.serial
	h = append(h, f)
	m.history[principal] = h[max(0, len(h)-1024):]
}

func (m *Model) reverse(client string, a obj) (obj, error) {
	h := m.history[m.principal(client)]
	sid, wid := str(a, "session_id"), str(a, "window_id")
	if sid != "" && m.Attached != nil && !m.Attached(client, sid) {
		return nil, conflict("client is not attached")
	}
	cursor := int(number(a["cursor"]))
	if cursor < 0 && a["cursor"] != nil {
		return nil, invalid("invalid cursor")
	}
	if cursor <= 0 && len(h) > 0 {
		cursor = h[len(h)-1].cursor
	}
	for i := len(h) - 1; i >= 0; i-- {
		f := h[i]
		if f.cursor >= cursor || sid != "" && sid != f.session || wid != "" && wid != f.window || str(a, "not_session_id") == f.session || str(a, "not_window_id") == f.window {
			continue
		}
		s := m.Session(f.session)
		if s == nil {
			continue
		}
		w, l := s.find(f.block)
		if w == nil || w.ID != f.window {
			continue
		}
		old := s.current()
		if s.focus(w, l, f.block) {
			m.publish(client, s, old)
		} else {
			m.remember(client, f)
		}
		return obj{"reversed": true, "cursor": f.cursor, "session_id": s.ID, "window_id": w.ID, "block_id": f.block}, nil
	}
	return obj{"reversed": false}, nil
}

func (s *Session) focus(w *Window, l *Layer, bid string) bool {
	changed := s.Active != w.ID || w.Focused != bid || l.Minimized
	s.Active = w.ID
	l.Minimized = false
	l.Focused = bid
	if w.Focused != bid {
		w.Zoomed = ""
		if l.Kind == "tiled" {
			if w.TiledZoomed != bid {
				w.TiledZoomed = ""
			}
			w.Zoomed = w.TiledZoomed
		}
	}
	w.Focused = bid
	return changed
}

// repairFocus is called after a block has moved or disappeared. An empty tiled
// layer stays in place while floating panes still exist.
func (w *Window) repairFocus() {
	if w.Zoomed != w.Focused {
		w.Zoomed = ""
	}
	if w.Layers[0].Root.find(w.TiledZoomed) == nil {
		if w.Zoomed == w.TiledZoomed {
			w.Zoomed = ""
		}
		w.TiledZoomed = ""
	}
	valid := false
	for _, l := range w.Layers {
		if l.Root.find(l.Focused) == nil {
			l.Focused = l.Root.first()
		}
		if !l.Minimized && l.Root.find(w.Focused) != nil {
			valid = true
			l.Focused = w.Focused
		}
	}
	if valid {
		return
	}
	w.Focused = ""
	w.Zoomed = ""
	for i := len(w.Layers) - 1; i >= 0; i-- {
		l := w.Layers[i]
		if !l.Minimized && l.Focused != "" {
			w.Focused = l.Focused
			if l.Kind == "tiled" {
				w.Zoomed = w.TiledZoomed
			}
			return
		}
	}
	// Removing the last visible pane can leave only minimized floats.
	for _, l := range w.Layers {
		if l.Focused != "" {
			l.Minimized = false
			w.Focused = l.Focused
			return
		}
	}
}

func (s *Session) step(method string, a obj, history []focus) (bool, error) {
	w := s.Window("")
	if w == nil {
		return false, conflict("There is no active window to navigate")
	}
	wrap := flag(a, "wrap", false)
	step := 1
	if strings.Contains(method, "previous") {
		step = -1
	}
	if strings.HasSuffix(method, "window") {
		idx, n := slices.Index(s.Windows, w)+step, len(s.Windows)
		if !wrap && (idx < 0 || idx >= n) {
			return false, nil
		}
		next := s.Windows[(idx+n)%n]
		s.Active = next.ID
		return w != next, nil
	}
	var next string
	if method == "session.focus_direction" {
		direction := str(a, "direction")
		switch direction {
		case "up", "down", "left", "right":
		default:
			return false, invalid("invalid focus direction")
		}
		next = w.neighbor(w.Focused, direction, wrap, history)
	} else {
		var order []string
		for _, l := range w.Layers {
			if !l.Minimized {
				order = append(order, l.Root.blocks()...)
			}
		}
		idx, n := slices.Index(order, w.Focused)+step, len(order)
		if n == 0 || !wrap && (idx < 0 || idx >= n) {
			return false, nil
		}
		next = order[(idx+n)%n]
	}
	if next == "" || next == w.Focused {
		return false, nil
	}
	_, l := s.find(next)
	return s.focus(w, l, next), nil
}

// Search along the requested axis for the nearest pane that overlaps this one
// across it. Of several as near, prefer the one focused most recently, then the
// one whose top-left corner is closest.
func (w *Window) neighbor(from, direction string, wrap bool, history []focus) string {
	rects := map[string]Rect{}
	var order []string
	var collect func(*Node, Rect)
	collect = func(n *Node, r Rect) {
		if n.Before == nil {
			rects[n.ID] = r
			order = append(order, n.ID)
			return
		}
		a, b := n.divide(r)
		collect(n.Before, a)
		collect(n.After, b)
	}
	// Visit the front layer first so equal distances prefer the visible pane.
	for _, l := range slices.Backward(w.Layers) {
		if !l.Minimized && l.Root != nil {
			collect(l.Root, l.Bounds)
		}
	}
	axis := 0
	if direction == "up" || direction == "down" {
		axis = 1
	}
	cross := 1 - axis
	here, ok := rects[from]
	if !ok {
		return ""
	}
	visited := make(map[string]int, len(history))
	for i, f := range history {
		visited[f.block] = i + 1
	}
	// Shared edges are computed by different routes and differ by rounding.
	const epsilon = 1e-10
	next, nearest, closest := "", 0.0, 0.0
	for _, id := range order {
		if id == from {
			continue
		}
		r := rects[id]
		gap := r[axis] - here[axis] - here[axis+2]
		if direction == "up" || direction == "left" {
			gap = here[axis] - r[axis] - r[axis+2]
		}
		if gap < -epsilon {
			if !wrap {
				continue
			}
			gap += 2
		}
		shared := min(here[cross]+here[cross+2], r[cross]+r[cross+2]) - max(here[cross], r[cross])
		if shared <= epsilon {
			continue
		}
		distance := math.Hypot(r[0]-here[0], r[1]-here[1])
		better := next == ""
		if !better {
			switch {
			case math.Abs(gap-nearest) > epsilon:
				better = gap < nearest
			case visited[id] != visited[next]:
				better = visited[id] > visited[next]
			default:
				better = distance < closest-epsilon
			}
		}
		if better {
			next, nearest, closest = id, gap, distance
		}
	}
	return next
}
