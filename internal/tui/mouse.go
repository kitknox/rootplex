package tui

import "strings"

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

func (u *ui) mouse(m Mouse) error {
	if u.drag != nil {
		d := *u.drag
		if m.Release || !m.Drag {
			u.drag = nil
		}
		if m.Drag || m.Release {
			return u.resizeDivider(d, m.X, m.Y)
		}
	}
	press := !m.Release && !m.Drag && m.Button == 0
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
	}
	frame := u.frames[cell.ID]
	wheel := m.Button == 64 || m.Button == 65
	if !frame.Mouse || m.Shift || u.mode == "copy" || u.readOnly {
		if wheel {
			step := 3
			if m.Button == 65 {
				step = -step
			}
			p.scroll = max(0, min(frame.Scrollback, p.scroll+step))
			p.dirty = true
		} else if press && u.mode == "copy" {
			u.copyRow = m.Y - cell.Y
		}
		return nil
	}
	mods := []string{}
	if m.Alt {
		mods = append(mods, "alt")
	}
	if m.Ctrl {
		mods = append(mods, "ctrl")
	}
	event := M{"x": (m.X-cell.X)*8 + 4, "y": (m.Y-cell.Y)*16 + 8, "mods": strings.Join(mods, "+")}
	if wheel {
		event["direction"] = "up"
		if m.Button == 65 {
			event["direction"] = "down"
		}
		return u.event(cell.ID, "wheel", event)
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
	return u.event(cell.ID, "mouse", event)
}
