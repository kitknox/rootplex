//go:build tmux

package tmux

import (
	"errors"
	"fmt"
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
	if strings.HasPrefix(name, "$") {
		for _, s := range b.sessions {
			if name == "$"+strconv.Itoa(s.ID) {
				return s, nil
			}
		}
	} else {
		if s := b.exactSession(strings.TrimPrefix(name, "=")); s != nil {
			return s, nil
		}
		if !strings.HasPrefix(name, "=") {
			var match *Session
			for _, s := range b.sessions {
				if strings.HasPrefix(s.Name, name) {
					if match != nil {
						return nil, fmt.Errorf("ambiguous session %q", name)
					}
					match = s
				}
			}
			if match != nil {
				return match, nil
			}
		}
	}
	return nil, fmt.Errorf("session %q was not found", name)
}

func relativeIndex(expr string, active, n int) (int, bool) {
	if n == 0 {
		return 0, false
	}
	switch expr {
	case "{start}", "{first}", "^":
		return 0, true
	case "{end}", "{last}", "$":
		return n - 1, true
	}
	if expr == "+" || expr == "-" {
		expr += "1"
	}
	if strings.HasPrefix(expr, "+") || strings.HasPrefix(expr, "-") {
		if step, err := strconv.ParseInt(expr, 10, 32); err == nil {
			return ((active+int(step))%n + n) % n, true
		}
	}
	return 0, false
}

// A numeric id names an object server-wide. A dotted or colon-qualified
// expression additionally limits the search to the specified parent.
func (b *bridge) resolve(raw string, kind targetKind) (target, error) {
	sel, rest, qualified := strings.Cut(raw, ":")
	if !qualified {
		sel, rest = "", raw
		if kind == sessionTarget && !strings.HasPrefix(raw, "@") && !strings.HasPrefix(raw, "%") || strings.HasPrefix(raw, "$") {
			sel, rest = raw, ""
		}
	}
	s, err := b.findSession(sel)
	if err != nil {
		return target{}, err
	}
	t := targetSession(s)
	window, pane, dotted := strings.Cut(rest, ".")
	if !dotted && (strings.HasPrefix(rest, "%") || kind == paneTarget && !strings.HasPrefix(rest, "@") && !qualified) {
		window, pane = "", rest
	}
	switch {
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
		if i, ok := relativeIndex(window, slices.Index(s.Windows, s.Active), len(s.Windows)); ok {
			win = s.Windows[i]
		} else {
			for _, w := range s.Windows {
				if strconv.Itoa(w.Index) == window || strings.TrimPrefix(window, "=") == w.Name {
					win = w
					break
				}
			}
			if win == nil && !strings.HasPrefix(window, "=") {
				for _, w := range s.Windows {
					if strings.HasPrefix(w.Name, window) {
						if win != nil {
							return target{}, fmt.Errorf("ambiguous window %q", window)
						}
						win = w
					}
				}
			}
		}
		if win == nil && !qualified && !dotted {
			if other := b.exactSession(window); other != nil {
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
			if i, ok := relativeIndex(pane, slices.Index(t.w.Panes, t.w.Active), len(t.w.Panes)); ok {
				return targetPane(t.w.Panes[i]), nil
			}
			for _, p := range t.w.Panes {
				if strconv.Itoa(p.Index) == pane || p.Name == pane {
					return targetPane(p), nil
				}
			}
		}
		if !qualified && !dotted {
			if other := b.exactSession(pane); other != nil {
				t = targetSession(other)
			} else {
				t, err = b.resolve(pane, windowTarget)
				if err != nil {
					return target{}, err
				}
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
