//go:build tmux

package tmux

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
)

type targetKind int

const (
	sessionTarget targetKind = iota
	windowTarget
	paneTarget
)

type target struct {
	s *Session
	w *Window
	p *Pane
}

func targetSession(s *Session) target {
	t := target{s: s}
	if s != nil {
		t.w = s.Active
		if t.w != nil {
			t.p = t.w.Active
		}
	}
	return t
}

func targetWindow(w *Window) target { return target{w.Session, w, w.Active} }
func targetPane(p *Pane) target     { return target{p.Window.Session, p.Window, p} }

func (t target) expand(template string) string {
	return format(template, t.s, t.w, t.p)
}

func (b *bridge) defaultSession() *Session {
	if b.current != nil {
		return b.current
	}
	if len(b.sessions) == 0 {
		return nil
	}
	if b.gateway != nil {
		if s := b.sessionByKey(b.selectedClientSession("")); s != nil {
			return s
		}
	}
	return b.sessions[0]
}

func (b *bridge) sessionByKey(key string) *Session {
	for _, s := range b.sessions {
		if s.Key == key {
			return s
		}
	}
	return nil
}

func (b *bridge) paneByKey(key string) *Pane {
	for _, s := range b.sessions {
		for _, w := range s.Windows {
			for _, p := range w.Panes {
				if p.Key == key {
					return p
				}
			}
		}
	}
	return nil
}

func (b *bridge) exactSession(name string) *Session {
	for _, s := range b.sessions {
		if s.Name == name {
			return s
		}
	}
	return nil
}

func (b *bridge) findSession(name string) (*Session, error) {
	if name == "" {
		if s := b.defaultSession(); s != nil {
			return s, nil
		}
		return nil, errors.New("no sessions available")
	}
	raw, exact := strings.CutPrefix(name, "=")
	if strings.HasPrefix(raw, "$") {
		for _, s := range b.sessions {
			if raw == "$"+strconv.Itoa(s.ID) {
				return s, nil
			}
		}
	} else {
		if s, err := namedTarget(b.sessions, func(s *Session) string { return s.Name }, "session", raw, exact); s != nil || err != nil {
			return s, err
		}
	}
	return nil, fmt.Errorf("session %q was not found", name)
}

// A label can occur more than once in an imported layout. An ambiguous
// match must never silently resolve to the first pane, window or session.
func namedTarget[T any](items []*T, label func(*T) string, kind, name string, exact bool) (*T, error) {
	if name == "" {
		return nil, nil
	}
	best := 4
	var selected *T
	ambiguous := false
	for _, item := range items {
		value := label(item)
		rank := 1
		switch {
		case value == name:
		case exact:
			continue
		case strings.HasPrefix(value, name):
			rank = 2
		default:
			if match, _ := path.Match(strings.ReplaceAll(name, "/", "\x00"), strings.ReplaceAll(value, "/", "\x00")); !match {
				continue
			}
			rank = 3
		}
		if rank < best {
			best, selected, ambiguous = rank, item, false
		} else if rank == best {
			ambiguous = true
		}
	}
	if ambiguous {
		return nil, fmt.Errorf("ambiguous %s %q", kind, name)
	}
	return selected, nil
}

func relativeIndex(expr string, active, n int) (int, bool) {
	if n == 0 {
		return 0, false
	}
	switch expr {
	case "{start}", "{first}", "^":
		return 0, true
	case "{end}", "$":
		return n - 1, true
	case "{next}":
		return (active + 1) % n, true
	case "{previous}":
		return (active + n - 1) % n, true
	}
	if expr == "+" || expr == "-" {
		expr += "1"
	}
	if strings.HasPrefix(expr, "+") || strings.HasPrefix(expr, "-") {
		if step, err := strconv.ParseInt(expr, 10, 32); err == nil && step != 0 {
			return ((active+int(step))%n + n) % n, true
		}
	}
	return 0, false
}

// A numeric id names an object server-wide. A dotted or colon-qualified
// expression additionally limits the search to the specified parent.
func (b *bridge) resolve(raw string, kind targetKind) (target, error) {
	switch raw {
	case "@", "{current}", "{active}":
		if b.current == nil {
			return target{}, errors.New("no attached client")
		}
		raw = ""
	case "~", "{marked}", "=", "{mouse}":
		return target{}, fmt.Errorf("no target for %q", raw)
	}
	sel, rest, qualified := strings.Cut(raw, ":")
	if !qualified {
		sel, rest = "", raw
		if kind == sessionTarget && !strings.HasPrefix(raw, "@") && !strings.HasPrefix(raw, "%") || strings.HasPrefix(raw, "$") && len(raw) > 1 {
			sel, rest = raw, ""
		}
	}
	s, err := b.findSession(sel)
	if err != nil {
		return target{}, err
	}
	t := targetSession(s)
	window, pane, dotted := strings.Cut(rest, ".")
	if !qualified && !dotted && (strings.HasPrefix(rest, "%") || kind == paneTarget && !strings.HasPrefix(rest, "@")) {
		window, pane = "", rest
	}
	window, exact := strings.CutPrefix(window, "=")
	if exact && window == "" {
		return target{}, errors.New("missing exact window name")
	}
	switch {
	case !exact && (window == "@" || window == "{current}"):
	case strings.HasPrefix(window, "@"):
		var win *Window
		for _, candidate := range b.sessions {
			if sel != "" && candidate != s {
				continue
			}
			for _, w := range candidate.Windows {
				if window == "@"+strconv.Itoa(w.ID) {
					win = w
					break
				}
			}
		}
		if win == nil {
			return target{}, fmt.Errorf("window %q was not found", window)
		}
		t = targetWindow(win)
	case window != "":
		var win *Window
		if !exact && (window == "!" || window == "{last}") {
			for _, w := range s.Windows {
				if w.Fields["window_last_flag"] == "1" {
					win = w
					break
				}
			}
			if win == nil {
				return target{}, errors.New("no previous window in this session")
			}
		} else if i, ok := relativeIndex(window, slices.Index(s.Windows, s.Active), len(s.Windows)); ok && !exact {
			win = s.Windows[i]
		} else {
			if i, err := strconv.ParseUint(window, 10, 31); err == nil {
				for _, w := range s.Windows {
					if w.Index == int(i) {
						win = w
						break
					}
				}
			}
			if win == nil {
				win, err = namedTarget(s.Windows, func(w *Window) string { return w.Name }, "window", window, exact)
				if err != nil {
					return target{}, err
				}
			}
		}
		if win == nil && !qualified && !dotted && !exact {
			if other, e := b.findSession(window); e == nil {
				win = other.Active
			}
		}
		if win == nil {
			return target{}, fmt.Errorf("window %q was not found", window)
		}
		t = targetWindow(win)
	}
	if strings.HasPrefix(pane, "%") {
		for _, candidate := range b.sessions {
			if sel != "" && candidate != s {
				continue
			}
			for _, w := range candidate.Windows {
				if window != "" && t.w != w {
					continue
				}
				for _, p := range w.Panes {
					if pane == "%"+strconv.Itoa(p.ID) {
						return targetPane(p), nil
					}
				}
			}
		}
		return target{}, fmt.Errorf("pane %q was not found", pane)
	}
	if pane != "" {
		if t.w != nil {
			if pane == "!" || pane == "{last}" {
				for _, p := range t.w.Panes {
					if p.Fields["pane_last"] == "1" {
						return targetPane(p), nil
					}
				}
				return target{}, errors.New("no previous pane in this window")
			}
			if i, ok := relativeIndex(pane, slices.Index(t.w.Panes, t.w.Active), len(t.w.Panes)); ok {
				return targetPane(t.w.Panes[i]), nil
			}
			if i, e := strconv.ParseUint(pane, 10, 31); e == nil {
				for _, p := range t.w.Panes {
					if p.Index == int(i) {
						return targetPane(p), nil
					}
				}
			}
			if p := edgePane(t.w, pane); p != nil {
				return targetPane(p), nil
			}
		}
		if !qualified && !dotted {
			t, err = b.resolve(pane, windowTarget)
			if err != nil {
				return target{}, err
			}
		} else {
			return target{}, fmt.Errorf("pane %q was not found", pane)
		}
	}
	if kind >= windowTarget && t.w == nil {
		return target{}, errors.New("session has no window")
	}
	if kind == paneTarget && t.p == nil {
		return target{}, errors.New("window has no pane")
	}
	return t, nil
}

// A creation target may name a vacant numeric slot. Preserve the session
// when compacting sparse slots, but never discard an invalid window selector.
func (b *bridge) destination(c command, fallback *Session) (target, error) {
	raw := c.get('t')
	adjacent := c.has('a') || c.has('b')
	session, window, qualified := strings.Cut(raw, ":")
	if !qualified {
		session, window = "", raw
		_, indexErr := strconv.ParseUint(raw, 10, 31)
		if strings.HasPrefix(raw, "$") || indexErr != nil && !strings.HasPrefix(raw, "@") && b.exactSession(strings.TrimPrefix(raw, "=")) != nil {
			session, window = raw, ""
		}
	}
	if strings.Contains(window, ".") || strings.HasPrefix(window, "%") {
		return target{}, errors.New("a window destination cannot include a pane")
	}
	if window == "" {
		if raw == "" && fallback != nil {
			return targetSession(fallback), nil
		}
		s, err := b.findSession(session)
		if err != nil {
			return target{}, err
		}
		return targetSession(s), nil
	}
	if !adjacent && (window == "+" || window == "+1") {
		s, err := b.findSession(session)
		if err != nil {
			return target{}, err
		}
		return targetSession(s), nil
	}
	if index, err := strconv.ParseUint(window, 10, 31); err == nil && !adjacent {
		s, err := b.findSession(session)
		if err != nil {
			return target{}, err
		}
		if int(index) >= len(s.Windows) {
			return targetSession(s), nil
		}
	}
	dest, err := b.resolve(raw, windowTarget)
	if err != nil {
		return target{}, err
	}
	if !adjacent {
		if !qualified && !strings.HasPrefix(window, "@") && dest.s.Name == window {
			return dest, nil
		}
		return target{}, fmt.Errorf("window index %d is already occupied", dest.w.Index)
	}
	return dest, nil
}

// Edge selectors sample the centre of the named edge or a corner.
func edgePane(w *Window, name string) *Pane {
	name = strings.ToLower(name)
	if strings.HasPrefix(name, "{") && strings.HasSuffix(name, "}") {
		name = name[1 : len(name)-1]
	}
	x, y := w.Width/2, w.Height/2
	switch name {
	case "top":
		y = 0
	case "bottom":
		y = w.Height - 1
	case "left":
		x = 0
	case "right":
		x = w.Width - 1
	case "top-left":
		x, y = 0, 0
	case "top-right":
		x, y = w.Width-1, 0
	case "bottom-left":
		x, y = 0, w.Height-1
	case "bottom-right":
		x, y = w.Width-1, w.Height-1
	default:
		return nil
	}
	var selected *Pane
	for _, p := range w.Panes {
		if x >= p.X && x < p.X+p.Width && y >= p.Y && y < p.Y+p.Height && (selected == nil || p.z < selected.z) {
			selected = p
		}
	}
	return selected
}
