package tui

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kitknox/rootplex/internal/terminal"
	"github.com/kitknox/rootplex/internal/wire"
)

func (u *ui) status() string {
	if u.prefix {
		return "Ctrl-B   ? help   d detach   c window   % or \" split   arrows focus"
	}
	if u.note != "" {
		return u.note
	}
	switch u.mode {
	case "window":
		return "Rename window > " + u.entry + "█"
	case "session":
		return "Rename session > " + u.entry + "█"
	case "close":
		return "Close this pane?  (y/n)"
	case "kill":
		return "Close this window and its panes?  (y/n)"
	case "copy":
		return "Scroll   ↑ ↓  PgUp PgDn   Space mark   Enter copy lines   q return"
	case "windows", "sessions", "panes":
		return fmt.Sprintf("%s  %d/%d   ‹ %s ›   arrows select   Enter open   Esc cancel", u.mode, u.choice+1, len(u.options), text(u.options[u.choice], "label"))
	case "help":
		return helpPages[u.choice]
	}
	if u.readOnly {
		return "Watching " + text(u.view, "label") + "   Ctrl-B d detach"
	}
	if p := u.panes[u.screen.Focused]; p != nil {
		if p.ended != "" {
			return p.ended
		}
		if p.scroll > 0 {
			return fmt.Sprintf("History  +%d   q return", p.scroll)
		}
	}
	if len(u.screen.Panes) == 0 {
		return "No visible panes   Ctrl-B c new window   Ctrl-B d detach"
	}
	return ""
}

var helpPages = []string{
	"1/4   d detach   c new window   % split right   \" split down   → more",
	"2/4   arrows focus   o cycle pane   z zoom   x close   u undo   → more",
	"3/4   n/p window   0–9 select   w windows   s sessions   , rename   → more",
	"4/4   [ scroll/copy   ] paste   mouse focus/resize   q return",
}

func (u *ui) change(method string, args M) error {
	if u.readOnly {
		return errors.New("read-only attachment")
	}
	if args == nil {
		args = M{}
	}
	if method != "client.undo_close" {
		args["session_id"] = u.sid
	}
	if _, e := u.call(method, args); e != nil {
		return e
	}
	return u.refresh()
}

func (u *ui) event(bid, kind string, p M) error {
	if u.readOnly || bid == "" {
		return nil
	}
	_, err := u.call("block.event", M{"session_id": u.sid, "block_id": bid, "event": M{"type": kind, "payload": p}})
	return err
}

func (u *ui) handle(ev Input) error {
	u.dirty = true
	if ev.Focus != "" {
		if ev.Focus == "out" {
			u.cancelDrag()
		}
		return u.event(u.screen.Focused, "focus", M{"action": ev.Focus})
	}
	if ev.Mouse != nil {
		return u.mouse(*ev.Mouse)
	}
	u.cancelDrag()
	u.note = ""
	if ev.Command == "prefix" {
		u.prefix = true
		return nil
	}
	u.prefix = false
	if ev.Command != "" {
		u.mode = ""
		return u.command(ev.Command)
	}
	if u.mode != "" {
		return u.modal(string(ev.Data))
	}
	id := u.screen.Focused
	p := u.panes[id]
	if p == nil {
		return nil
	}
	if p.scroll > 0 {
		p.scroll = 0
		p.dirty = true
		if string(ev.Data) == "q" || string(ev.Data) == "\x1b" {
			return nil
		}
	}
	if u.readOnly {
		return nil
	}
	s := string(ev.Data)
	if !ev.Paste {
		if k := cursorKey(s); k != "" {
			return u.event(id, "key", M{"key": k})
		}
	}
	if ev.Paste && !u.frames[id].BracketedPaste {
		s = strings.TrimSuffix(strings.TrimPrefix(s, pasteStart), pasteEnd)
	}
	if s == "" {
		return nil
	}
	return u.block(id, "write", M{"data": s})
}

// Key encoding depends on the focused program's cursor-key mode, which can
// change before the next frame reaches the client.
func cursorKey(s string) string {
	if len(s) != 3 || s[0] != '\x1b' || s[1] != '[' && s[1] != 'O' {
		return ""
	}
	switch s[2] {
	case 'H':
		return "home"
	case 'F':
		return "end"
	}
	if dir := arrow(s); dir != "" {
		return "arrow_" + dir
	}
	return ""
}

func arrow(key string) string {
	switch key {
	case "\x1b[A", "\x1bOA", "k":
		return "up"
	case "\x1b[B", "\x1bOB", "j":
		return "down"
	case "\x1b[C", "\x1bOC", "l":
		return "right"
	case "\x1b[D", "\x1bOD", "h":
		return "left"
	}
	return ""
}

func (u *ui) command(key string) error {
	s := u.screen
	layout := M{"block": M{"flavor": wire.Terminal + ".shell"}}
	switch key {
	case "d":
		return errDetach
	case "?":
		u.mode = "help"
		u.choice = 0
		return nil
	case "r":
		u.display = Display{}
		return u.refresh()
	case "s", "(", ")":
		reply, err := u.call("session.list", M{})
		if err != nil {
			return err
		}
		if err = u.choose("sessions", values(reply["sessions"]), "session_id", u.sid); err != nil {
			return err
		}
		if key == "s" {
			return nil
		}
		n := 1
		if key == "(" {
			n = -1
		}
		u.choice = (u.choice + len(u.options) + n) % len(u.options)
		return u.acceptChoice()
	case "[":
		if p := u.panes[s.Focused]; p != nil {
			u.mode = "copy"
			u.copyRow = max(0, len(u.frames[p.bid].Rows)-1)
			u.copyStart = noMark
		}
		return nil
	}
	if u.readOnly {
		return errors.New("read-only attachment")
	}
	switch key {
	case "c":
		return u.change("session.new_window", M{"layout": layout, "focus": true})
	case "%", "\"":
		direction := "horizontal"
		if key == "\"" {
			direction = "vertical"
		}
		return u.change("session.new_split", M{"anchor_id": s.Focused, "direction": direction, "side": "after", "layout": layout, "focus": true})
	case "*":
		return u.change("session.new_layer", M{"layout": layout, "focus": true, "bounds": []float64{.15, .15, .7, .7}})
	case "n", "p", "o":
		method := map[string]string{"n": "focus_next_window", "p": "focus_previous_window", "o": "focus_next_pane"}[key]
		return u.change("session."+method, M{"wrap": true})
	case "l":
		if u.previousWindow != "" {
			return u.change("session.focus_window", M{"window_id": u.previousWindow})
		}
	case ";":
		if u.previousPane != "" {
			return u.change("session.focus_block", M{"block_id": u.previousPane})
		}
	case "w":
		return u.choose("windows", values(u.view["windows"]), "window_id", s.Window)
	case "q":
		var panes []any
		for _, p := range s.Panes {
			panes = append(panes, M{"block_id": p.ID, "label": p.Label})
		}
		return u.choose("panes", panes, "block_id", s.Focused)
	case "z":
		return u.change("session.zoom_block", M{"block_id": s.Focused})
	case "x":
		u.mode = "close"
		return nil
	case "&":
		u.mode = "kill"
		return nil
	case "u":
		return u.change("client.undo_close", nil)
	case ",", "$":
		u.mode = "window"
		if key == "$" {
			u.mode = "session"
		}
		u.entry = ""
		return nil
	case "]":
		if u.buffer != "" {
			if p := u.panes[s.Focused]; p != nil && p.scroll > 0 {
				p.scroll = 0
				p.dirty = true
			}
			return u.event(s.Focused, "paste", M{"text": u.buffer})
		}
	default:
		if len(key) == 1 && key[0] >= '0' && key[0] <= '9' {
			idx := int(key[0] - '0')
			windows := values(u.view["windows"])
			if idx < len(windows) {
				return u.change("session.focus_window", M{"window_id": lookup(windows[idx])["window_id"]})
			}
		}
		if dir := arrow(key); dir != "" {
			return u.change("session.focus_direction", M{"direction": dir, "wrap": true})
		}
		if len(key) == 6 && strings.HasPrefix(key, "\x1b[1;5") {
			return u.adjust(arrow("\x1b[" + key[5:]))
		}
	}
	return nil
}

func (u *ui) choose(kind string, items []any, id, current string) error {
	if len(items) == 0 {
		return errors.New("nothing to select")
	}
	u.mode = kind
	u.choice = 0
	u.options = nil
	for i, v := range items {
		m := lookup(v)
		if text(m, id) == current {
			u.choice = i
		}
		u.options = append(u.options, m)
	}
	return nil
}

func (u *ui) acceptChoice() error {
	m, kind := u.options[u.choice], u.mode
	u.mode = ""
	switch kind {
	case "sessions":
		if err := u.joinSession(text(m, "session_id")); err != nil {
			return err
		}
		return u.arrange()
	case "windows":
		return u.change("session.focus_window", M{"window_id": m["window_id"]})
	default:
		return u.change("session.focus_block", M{"block_id": m["block_id"]})
	}
}

func (u *ui) modal(key string) error {
	if key == "\x1b" || key == "\x03" {
		u.leaveMode()
		return nil
	}
	switch u.mode {
	case "window", "session":
		for _, r := range key {
			switch r {
			case '\r', '\n':
				mode := u.mode
				u.mode = ""
				if mode == "session" {
					return u.change("session.set_label", M{"label": u.entry})
				}
				return u.change("session.set_window_label", M{"window_id": u.screen.Window, "label": u.entry})
			case '\b', 127:
				_, n := utf8.DecodeLastRuneInString(u.entry)
				u.entry = u.entry[:len(u.entry)-n]
			case 21:
				u.entry = ""
			default:
				if unicode.IsPrint(r) && utf8.RuneCountInString(u.entry) < 64 {
					u.entry += string(r)
				}
			}
		}
	case "close", "kill":
		mode := u.mode
		u.mode = ""
		if key == "y" || key == "Y" {
			args := M{"undoable": true}
			if u.revision >= 33 {
				args = M{"undoable_for_secs": 60}
			}
			if mode == "kill" {
				args["window_id"] = u.screen.Window
				return u.change("session.close_window", args)
			}
			args["block_id"] = u.screen.Focused
			return u.change("block.close", args)
		}
	case "copy":
		return u.copyKey(key)
	default:
		n := len(u.options)
		if u.mode == "help" {
			n = len(helpPages)
		}
		switch {
		case key == "q":
			u.mode = ""
		case key == "\r" || key == "\n":
			if u.mode == "help" {
				u.mode = ""
			} else {
				return u.acceptChoice()
			}
		case arrow(key) == "up" || arrow(key) == "left":
			u.choice = (u.choice + n - 1) % n
		case arrow(key) == "down" || arrow(key) == "right" || key == " ":
			u.choice = (u.choice + 1) % n
		case len(key) == 1 && key[0] >= '0' && key[0] <= '9' && int(key[0]-'0') < n && u.mode != "help":
			u.choice = int(key[0] - '0')
			return u.acceptChoice()
		}
	}
	return nil
}

func (u *ui) leaveMode() {
	if u.mode == "copy" {
		if p := u.panes[u.screen.Focused]; p != nil {
			p.scroll = 0
			p.dirty = true
		}
	}
	u.mode = ""
}

func (u *ui) copyKey(key string) error {
	p := u.panes[u.screen.Focused]
	if p == nil {
		u.mode = ""
		return nil
	}
	u.updateFrame(p)
	f := u.frames[p.bid]
	n := len(f.Rows)
	if n == 0 {
		return nil
	}
	switch {
	case key == "q":
		u.leaveMode()
	case key == "\x1b[5~" || key == "\x02":
		p.scroll = min(p.scroll+n-1, f.Scrollback)
	case key == "\x1b[6~" || key == "\x06":
		p.scroll = max(0, p.scroll-n+1)
	case key == "g":
		p.scroll = f.Scrollback
		u.copyRow = 0
	case key == "G":
		p.scroll = 0
		u.copyRow = n - 1
	case arrow(key) == "up":
		if u.copyRow > 0 {
			u.copyRow--
		} else {
			p.scroll = min(p.scroll+1, f.Scrollback)
		}
	case arrow(key) == "down":
		if u.copyRow < n-1 {
			u.copyRow++
		} else {
			p.scroll = max(0, p.scroll-1)
		}
	case key == " " || key == "v":
		u.copyStart = u.copyRow - p.scroll
	case key == "\r" || key == "y":
		start, end := u.copyRow-p.scroll, u.copyRow-p.scroll
		if u.copyStart != noMark {
			start = u.copyStart
		}
		if start > end {
			start, end = end, start
		}
		var out []string
		for row := max(start, -f.Scrollback); row <= min(end, n-1) && len(out) < 4096; {
			off := min(f.Scrollback, max(0, -row))
			frame := p.mirror.Frame(off)
			if row+off >= len(frame.Rows) {
				break
			}
			for row+off < len(frame.Rows) && row <= end {
				out = append(out, plainLine(frame.Rows[row+off]))
				row++
			}
		}
		u.buffer = strings.Join(out, "\n")
		u.leaveMode()
		u.flash(fmt.Sprintf("Copied %d lines   Ctrl-B ] to paste", len(out)))
	}
	p.dirty = true
	return nil
}

func plainLine(s string) string {
	var b strings.Builder
	for len(s) > 0 {
		if s[0] == '\x1b' {
			if n, _ := escape(s); n > 0 {
				s = s[n:]
				continue
			}
		}
		b.WriteByte(s[0])
		s = s[1:]
	}
	return strings.TrimRight(b.String(), " ")
}

// Draw the local copy cursor without changing the cached terminal rows.
func (u *ui) renderFrames() map[string]terminal.Frame {
	if s := u.selection; s != nil && s.start != s.end {
		frames := maps.Clone(u.frames)
		f := frames[s.ID]
		f.Rows = slices.Clone(f.Rows)
		a, b := s.bounds()
		for y := a.y; y <= b.y; y++ {
			left, right := 0, s.W
			if y == a.y {
				left = a.x
			}
			if y == b.y {
				right = b.x + 1
			}
			f.Rows[y], _ = clipRange(f.Rows[y], s.W, true, left, right)
		}
		f.CursorVisible = false
		frames[s.ID] = f
		return frames
	}
	if u.mode != "copy" {
		return u.frames
	}
	frames := maps.Clone(u.frames)
	id := u.screen.Focused
	f := frames[id]
	p := u.panes[id]
	if p == nil || len(f.Rows) == 0 {
		return frames
	}
	u.copyRow = min(u.copyRow, len(f.Rows)-1)
	f.Rows = slices.Clone(f.Rows)
	for i, row := range f.Rows {
		y := i - p.scroll
		if i == u.copyRow || u.copyStart != noMark && y >= min(u.copyStart, u.copyRow-p.scroll) && y <= max(u.copyStart, u.copyRow-p.scroll) {
			f.Rows[i] = "\x1b[7m" + plainLine(row) + " \x1b[0m"
		}
	}
	f.CursorVisible = false
	frames[id] = f
	return frames
}
