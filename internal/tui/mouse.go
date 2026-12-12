package tui

import (
	"errors"
	"slices"
	"strings"
)

const noMark = -1 << 30

func (u *ui) resizeDivider(d Divider, x, y int) error {
	return u.change("session.resize_pane", M{"direction": d.Direction, "before_block_id": d.Before, "after_block_id": d.After, "ratio": d.Ratio(x, y)})
}

func (u *ui) adjust(direction string) error {
	step := 1
	if direction == "up" || direction == "left" {
		step = -1
	}
	vertical := direction == "up" || direction == "down"
	for _, p := range u.screen.Panes {
		if !p.Focused {
			continue
		}
		for i := len(u.screen.Dividers) - 1; i >= 0; i-- {
			d := u.screen.Dividers[i]
			if (d.Direction == "vertical") != vertical || !d.Bounds.Contains(p.X, p.Y) {
				continue
			}
			if vertical {
				return u.resizeDivider(d, d.X, d.Y+step)
			}
			return u.resizeDivider(d, d.X+step, d.Y)
		}
	}
	return nil
}

type point struct{ x, y int }

type selection struct {
	Pane
	start, end point
}

func (s *selection) move(m Mouse) {
	s.end = point{min(s.W-1, max(0, m.X-s.X)), min(s.H-1, max(0, m.Y-s.Y))}
}

func (s *selection) bounds() (point, point) {
	a, b := s.start, s.end
	if a.y > b.y || a.y == b.y && a.x > b.x {
		return b, a
	}
	return a, b
}

func (u *ui) cancelDrag() {
	u.drag = nil
	u.selection = nil
}

func (u *ui) finishSelection(s *selection) error {
	u.selection = nil
	p := u.panes[s.ID]
	if p == nil || s.start == s.end {
		return nil
	}
	a, b := s.bounds()
	scroll := p.paintedScroll
	if p.dirty {
		// The display stayed frozen during the drag. Account for lines
		// appended at the bottom and never copy unseen replacement text.
		old := u.frames[s.ID]
		scroll = p.mirror.Scroll()
		if p.paintedScroll == 0 {
			scroll = max(0, p.mirror.Frame(0).Scrollback-old.Scrollback)
		}
		now := p.mirror.Frame(scroll)
		if now.Columns != old.Columns || b.y >= len(now.Rows) || !slices.Equal(old.Rows[a.y:b.y+1], now.Rows[a.y:b.y+1]) {
			return errors.New("selected rows changed during the drag")
		}
	}
	text, err := p.mirror.SelectionText(a.x, a.y-scroll, b.x, b.y-scroll)
	if err != nil {
		return err
	}
	if text != "" {
		u.buffer = text
		u.flash("Copied selection   Ctrl-B ] to paste")
	}
	return nil
}

func (u *ui) mouse(m Mouse) error {
	wheel := m.Button == 64 || m.Button == 65
	press := !m.Release && !m.Drag && m.Button == 0
	// Some hosts synthesize wheel reports between drag samples near an
	// edge. Keep a local gesture bound to its starting pane or separator.
	if press {
		u.cancelDrag()
	} else if u.selection != nil || u.drag != nil {
		if wheel || m.Button != 0 && !(m.Release && m.Button == 3) {
			return nil
		}
	}
	if s := u.selection; s != nil {
		s.move(m)
		if m.Release {
			return u.finishSelection(s)
		}
		return nil
	}
	if u.drag != nil {
		d := *u.drag
		if m.Release {
			u.drag = nil
		}
		return u.resizeDivider(d, m.X, m.Y)
	}
	if press && !u.readOnly {
		if id := u.screen.WindowAt(m.X, m.Y); id != "" {
			u.leaveMode()
			return u.change("session.focus_window", M{"window_id": id})
		}
		if d, ok := u.screen.DividerAt(m.X, m.Y); ok {
			u.drag = &d
			return nil
		}
	}
	cell, ok := u.screen.PaneAt(m.X, m.Y)
	if !ok {
		return nil
	}
	p := u.panes[cell.ID]
	if p == nil {
		return nil
	}
	if press && !u.readOnly && cell.ID != u.screen.Focused {
		u.leaveMode()
		if e := u.change("session.focus_block", M{"block_id": cell.ID}); e != nil {
			return e
		}
		if u.panes[cell.ID] != p {
			return nil
		}
	}
	if press {
		// A wheel burst and the press may arrive in a single read.
		u.updateFrame(p)
	}
	frame := u.frames[cell.ID]
	if !frame.Mouse || p.scroll > 0 || m.Shift || u.mode == "copy" || u.readOnly {
		if wheel {
			step := 3
			if m.Button == 65 {
				step = -step
			}
			p.scroll = max(0, min(frame.Scrollback, p.scroll+step))
			p.dirty = true
		} else if press && frame.Columns > 0 && len(frame.Rows) > 0 {
			cell.W, cell.H = min(cell.W, frame.Columns), min(cell.H, len(frame.Rows))
			if cell.Contains(m.X, m.Y) {
				s := &selection{Pane: cell}
				s.move(m)
				s.start = s.end
				u.selection = s
				if u.mode == "copy" && cell.ID == u.screen.Focused {
					u.copyRow = s.start.y
				}
			}
		}
		return nil
	}
	kind, event := applicationMouse(cell, m)
	return u.event(cell.ID, kind, event)
}

func applicationMouse(cell Pane, m Mouse) (string, M) {
	mods := []string{}
	if m.Alt {
		mods = append(mods, "alt")
	}
	if m.Ctrl {
		mods = append(mods, "ctrl")
	}
	event := M{"x": m.X - cell.X, "y": m.Y - cell.Y, "mods": strings.Join(mods, "+")}
	if m.Button == 64 || m.Button == 65 {
		event["delta_y"] = -1
		if m.Button == 65 {
			event["delta_y"] = 1
		}
		return "wheel", event
	}
	if m.Button >= 0 && m.Button < 3 {
		event["button"] = []string{"left", "middle", "right"}[m.Button]
	}
	event["action"] = "press"
	if m.Drag {
		event["action"] = "motion"
	}
	if m.Release {
		event["action"] = "release"
	}
	return "mouse", event
}
