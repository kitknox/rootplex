package tui

import (
	"cmp"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/kitknox/rootplex/internal/terminal"
)

type M = map[string]any

// All geometry in this package is zero-based, in terminal cells. Rectangles
// exclude their right and bottom edges.
type Rect struct{ X, Y, W, H int }

func (r Rect) Contains(x, y int) bool { return x >= r.X && y >= r.Y && x < r.X+r.W && y < r.Y+r.H }

type Pane struct {
	Rect
	ID, Label, Flavor string
	Focused           bool
}
type Divider struct {
	Rect
	Direction, Before, After string
	Bounds                   Rect
	active                   bool
}

// Ratio inverts the pixel-to-cell rounding used by splitLayout. The split
// itself consumes one cell. Both adjacent panes must retain at least one.
func (d Divider) Ratio(x, y int) float64 {
	offset, space := x-d.Bounds.X, d.Bounds.W-1
	if d.Direction == "vertical" {
		offset, space = y-d.Bounds.Y, d.Bounds.H-1
	}
	if space < 2 {
		return .5
	}
	return float64(max(1, min(offset, space-1))) / float64(space)
}

type plane struct {
	Rect
	startPane, endPane, startDivider, endDivider int
	floating, focused                            bool
}

type statusTab struct {
	x, w      int
	id, label string
}

type Screen struct {
	W, H            int
	Panes           []Pane
	Dividers        []Divider
	Focused, Window string
	planes          []plane
	tabs            []statusTab
	name            string
	zoomed          bool
}

func (s Screen) PaneAt(x, y int) (Pane, bool) {
	for i := len(s.planes) - 1; i >= 0; i-- {
		layer := s.planes[i]
		if !layer.Contains(x, y) {
			continue
		}
		for _, p := range s.Panes[layer.startPane:layer.endPane] {
			if p.Contains(x, y) {
				return p, true
			}
		}
		break
	}
	return Pane{}, false
}

func (s Screen) DividerAt(x, y int) (Divider, bool) {
	for i := len(s.planes) - 1; i >= 0; i-- {
		layer := s.planes[i]
		if !layer.Contains(x, y) {
			continue
		}
		for _, d := range s.Dividers[layer.startDivider:layer.endDivider] {
			if d.Contains(x, y) {
				return d, true
			}
		}
		break
	}
	return Divider{}, false
}

func (s Screen) WindowAt(x, y int) string {
	if s.H > 1 && y == s.H-1 {
		for _, t := range s.tabs {
			if x >= t.x && x < t.x+t.w {
				return t.id
			}
		}
	}
	return ""
}

func fraction(v any) float64 {
	n, _ := v.(float64)
	if math.IsNaN(n) {
		return 0
	}
	return max(0, min(1, n))
}

func geometry(v any, viewport Rect) Rect {
	values := values(v)
	if len(values) != 4 {
		return viewport
	}
	x, y, w, h := fraction(values[0]), fraction(values[1]), fraction(values[2]), fraction(values[3])
	cell := func(f float64, n int) int { return int(math.Round(f * float64(n))) }
	left, top := min(viewport.W-1, cell(x, viewport.W)), min(viewport.H-1, cell(y, viewport.H))
	right, bottom := min(viewport.W, cell(x+w, viewport.W)), min(viewport.H, cell(y+h, viewport.H))
	return Rect{left, top, max(1, right-left), max(1, bottom-top)}
}

// Layout interprets the split tree, reserving separators before subdividing
// the remaining cells. Rounding each pane independently would leave gaps.
func Layout(view M, w, h int) Screen {
	s := Screen{W: max(0, w), H: max(0, h), Window: text(view, "active_window_id")}
	if w < 1 || h < 1 {
		return s
	}
	viewport := Rect{W: w, H: max(1, h-1)}
	windows := values(view["windows"])
	var win M
	for _, v := range windows {
		if m := lookup(v); text(m, "window_id") == s.Window {
			win = m
			break
		}
	}
	if win == nil && len(windows) > 0 {
		win = lookup(windows[0])
		s.Window = text(win, "window_id")
	}
	s.Focused = text(win, "focused_block_id")
	zoom, tiled := text(win, "zoomed_block_id"), text(win, "tiled_zoomed_block_id")
	s.zoomed = zoom != "" || tiled != ""
	s.statusTabs(cmp.Or(text(view, "label"), "rootplex"), windows)
	for _, v := range values(win["layers"]) {
		layer := lookup(v)
		if layer["state"] == "minimized" {
			continue
		}
		root := lookup(layer["layout"])
		if root == nil {
			continue
		}
		blocks := map[string]M{}
		for _, b := range values(layer["blocks"]) {
			block := lookup(b)
			blocks[text(block, "block_id")] = block
		}
		floating := layer["kind"] == "floating"
		area := geometry(layer["bounds"], viewport)
		if zoom != "" {
			if !treeHas(root, zoom) {
				continue
			}
			root = M{"block_id": zoom}
			area, floating = viewport, false
		} else if !floating && tiled != "" && treeHas(root, tiled) {
			root = M{"block_id": tiled}
		}
		pl := plane{Rect: area, startPane: len(s.Panes), startDivider: len(s.Dividers), floating: floating, focused: treeHas(root, s.Focused)}
		if floating && area.W >= 3 && area.H >= 3 {
			area = Rect{area.X + 1, area.Y + 1, area.W - 2, area.H - 2}
		} else {
			pl.floating = false
		}
		s.splitLayout(root, area, blocks)
		pl.endPane, pl.endDivider = len(s.Panes), len(s.Dividers)
		if pl.endPane > pl.startPane {
			s.planes = append(s.planes, pl)
		}
	}
	if s.Focused == "" && len(s.Panes) > 0 {
		s.Focused = s.Panes[0].ID
		s.Panes[0].Focused = true
	}
	return s
}

func treeHas(n M, id string) bool {
	if n == nil || id == "" {
		return false
	}
	if n["block_id"] == id {
		return true
	}
	d := lookup(n["split"])
	return treeHas(lookup(d["before"]), id) || treeHas(lookup(d["after"]), id)
}

func (s *Screen) splitLayout(n M, r Rect, blocks map[string]M) {
	if id := text(n, "block_id"); id != "" {
		b := blocks[id]
		s.Panes = append(s.Panes, Pane{Rect: r, ID: id, Label: text(b, "label"), Flavor: text(b, "flavor"), Focused: id == s.Focused})
		return
	}
	split := lookup(n["split"])
	left, right := lookup(split["before"]), lookup(split["after"])
	if left == nil || right == nil {
		return
	}
	dir := text(split, "direction")
	space := r.W - 1
	if dir == "vertical" {
		space = r.H - 1
	}
	if space < 2 {
		// Tiny windows have no room for a divider. Keep the side with
		// keyboard focus until a resize makes both visible again.
		if treeHas(right, s.Focused) {
			left = right
		}
		s.splitLayout(left, r, blocks)
		return
	}
	ratio := fraction(split["ratio"])
	if ratio == 0 || ratio == 1 {
		ratio = .5
	}
	size := min(space-1, max(1, int(math.Round(float64(space)*ratio))))
	a, b, edge := r, r, r
	if dir == "vertical" {
		a.H, b.H, b.Y = size, space-size, r.Y+size+1
		edge.Y, edge.H = r.Y+size, 1
	} else {
		a.W, b.W, b.X = size, space-size, r.X+size+1
		edge.X, edge.W = r.X+size, 1
	}
	first := len(s.Panes)
	s.splitLayout(left, a, blocks)
	second := len(s.Panes)
	s.splitLayout(right, b, blocks)
	if first == second || second == len(s.Panes) {
		return
	}
	d := Divider{Rect: edge, Direction: dir, Bounds: r, Before: s.Panes[second-1].ID, After: s.Panes[second].ID}
	for _, p := range s.Panes[first:] {
		d.active = p.Focused && ((dir == "vertical" && (p.Y+p.H == edge.Y || p.Y == edge.Y+1)) || (dir == "horizontal" && (p.X+p.W == edge.X || p.X == edge.X+1)))
		if d.active {
			break
		}
	}
	s.Dividers = append(s.Dividers, d)
}

// Display tracks the complete, composited rows of the preceding frame. A
// resize invalidates all of them. It is owned by the terminal's draw loop.
type Display struct {
	rows   []string
	width  int
	cursor string
}

func (s Screen) Render(frames map[string]terminal.Frame, message string) string {
	return s.RenderDiff(frames, message, nil)
}

const (
	normal        = "\x1b[0m"
	border        = "\x1b[0;38;5;244m"
	highlight     = "\x1b[0;1;38;5;42m"
	statusBase    = "\x1b[0;38;5;252;48;5;236m"
	statusName    = "\x1b[0;1;38;5;232;48;5;42m"
	statusActive  = "\x1b[0;1;38;5;232;48;5;116m"
	statusMessage = "\x1b[0;1;38;5;232;48;5;221m"
)

func cup(x, y int) string {
	return "\x1b[" + strconv.Itoa(y+1) + ";" + strconv.Itoa(x+1) + "H"
}

func (s Screen) RenderDiff(frames map[string]terminal.Frame, message string, prior *Display) string {
	if s.W <= 0 || s.H <= 0 {
		return ""
	}
	rows := make([]strings.Builder, s.H)
	paint := func(x, y int, style, value string) {
		if value == "" {
			return
		}
		rows[y].WriteString(cup(x, y))
		rows[y].WriteString(style)
		rows[y].WriteString(value)
	}
	cursor := ""
	for _, pl := range s.planes {
		if pl.floating {
			style := border
			if pl.focused {
				style = highlight
			}
			bar := strings.Repeat("─", pl.W-2)
			paint(pl.X, pl.Y, style, "┌"+bar+"┐")
			paint(pl.X, pl.Y+pl.H-1, style, "└"+bar+"┘")
			body := "│" + strings.Repeat(" ", pl.W-2) + "│"
			for y := pl.Y + 1; y < pl.Y+pl.H-1; y++ {
				paint(pl.X, y, style, body)
			}
		}
		for _, p := range s.Panes[pl.startPane:pl.endPane] {
			f := frames[p.ID]
			for y := range p.H {
				var content string
				if y < len(f.Rows) {
					// Trust the mirror's cell count and sanitized SGR when
					// it fits. Only a pending resize or read-only viewport
					// needs to truncate a terminal row.
					content = f.Rows[y]
					if f.Columns == 0 || f.Columns > p.W {
						content, _ = clip(content, p.W, true)
					}
				}
				// The main plane is already cleared by the row erasure.
				if !pl.floating && len(s.planes) > 1 && pl.startPane > 0 {
					paint(p.X, p.Y+y, normal, strings.Repeat(" ", p.W))
				}
				paint(p.X, p.Y+y, normal, content)
			}
			if p.Focused && f.CursorVisible && f.CursorX >= 0 && f.CursorY >= 0 && f.CursorX < p.W && f.CursorY < p.H {
				x, y := p.X+f.CursorX, p.Y+f.CursorY
				if top, ok := s.PaneAt(x, y); ok && top.ID == p.ID {
					cursor = cup(x, y) + "\x1b[?25h"
				}
			}
		}
		for _, d := range s.Dividers[pl.startDivider:pl.endDivider] {
			style := border
			if d.active {
				style = highlight
			}
			if d.Direction == "horizontal" {
				for y := range d.H {
					paint(d.X, d.Y+y, style, "│")
				}
			} else {
				paint(d.X, d.Y, style, strings.Repeat("─", d.W))
			}
		}
	}
	if s.H > 1 {
		s.status(&rows[s.H-1], message)
	}
	full := prior == nil || prior.width != s.W || len(prior.rows) != len(rows)
	var out strings.Builder
	if full && prior != nil {
		prior.width = s.W
		prior.rows = make([]string, len(rows))
	}
	for y := range rows {
		line := rows[y].String()
		if !full && prior.rows[y] == line {
			continue
		}
		if prior != nil {
			prior.rows[y] = line
		}
		if out.Len() == 0 {
			out.WriteString("\x1b[?2026h\x1b[?25l\x1b[?7l")
		}
		out.WriteString(cup(0, y))
		out.WriteString(normal + "\x1b[2K")
		out.WriteString(line)
	}
	painted := out.Len() > 0
	if painted {
		out.WriteString(normal + "\x1b[?7h")
	} else if prior != nil && prior.cursor == cursor {
		return ""
	} else if cursor == "" {
		out.WriteString("\x1b[?25l")
	}
	if prior != nil {
		prior.cursor = cursor
	}
	out.WriteString(cursor)
	if painted {
		out.WriteString("\x1b[?2026l")
	}
	return out.String()
}

func (s Screen) clockWidth() int {
	if s.W >= 52 {
		return 12
	}
	if s.W >= 28 {
		return 7
	}
	return 0
}

func (s *Screen) statusTabs(name string, windows []any) {
	// Keep the active tab on-screen even if earlier tabs must scroll away.
	available := s.W - s.clockWidth()
	var x int
	if available > 10 {
		s.name, x = clip(" "+name+" ", min(24, available/3), false)
	}
	area := available - x
	width := 0
	activeSeen := false
	for i, v := range windows {
		window := lookup(v)
		title := " " + strconv.Itoa(i) + ":" + text(window, "label")
		id := text(window, "window_id")
		if id == s.Window {
			if s.zoomed {
				title += " Z"
			}
			title += "*"
		}
		title, w := clip(title+" ", min(area, 24), false)
		if width+w > area && activeSeen {
			break
		}
		for len(s.tabs) > 0 && width+w > area {
			width -= s.tabs[0].w
			s.tabs = s.tabs[1:]
		}
		s.tabs = append(s.tabs, statusTab{id: id, label: title, w: w})
		width += w
		activeSeen = activeSeen || id == s.Window
	}
	for i := range s.tabs {
		s.tabs[i].x = x
		x += s.tabs[i].w
	}
}

func (s Screen) status(b *strings.Builder, message string) {
	y := s.H - 1
	b.WriteString(cup(0, y) + statusBase + "\x1b[2K")
	if message != "" {
		msg, _ := clip(" "+message+" ", s.W, false)
		b.WriteString(statusMessage + msg)
		return
	}
	b.WriteString(statusName + s.name)
	for _, tab := range s.tabs {
		style := statusBase
		if tab.id == s.Window {
			style = statusActive
		}
		b.WriteString(cup(tab.x, y) + style + tab.label)
	}
	if w := s.clockWidth(); w > 0 {
		pattern := " 15:04 "
		if w > 7 {
			pattern = " Mon  15:04 "
		}
		b.WriteString(cup(s.W-w, y) + statusBase + time.Now().Format(pattern))
	}
}

// clip passes SGR from a mirror row and strips control sequences from all
// labels and status messages. Never cut UTF-8, an SGR parameter or a wide
// glyph in half at a pane edge.
func clip(text string, limit int, styled bool) (string, int) {
	return clipRange(text, limit, styled, 0, 0)
}

// Highlight the half-open range of cells, keeping a wide glyph together
// and restoring the mirror's style after the selection.
func clipRange(text string, limit int, styled bool, left, right int) (string, int) {
	if limit <= 0 {
		return "", 0
	}
	var result strings.Builder
	cells := 0
	joined, flag := false, false
	selected := false
	styleBefore := normal
	for len(text) > 0 {
		if text[0] == 27 {
			length, style := escape(text)
			if styled && style {
				styleBefore = text[:length]
				result.WriteString(styleBefore)
				if selected {
					result.WriteString("\x1b[7m")
				}
			}
			text = text[length:]
			continue
		}
		r, n := utf8.DecodeRuneInString(text)
		text = text[n:]
		if unicode.IsControl(r) {
			continue
		}
		if r == 0x200d {
			joined = true
		}
		w := runeCells(r)
		if w > 0 {
			regional := r >= 0x1f1e6 && r <= 0x1f1ff
			if joined || regional && flag {
				w = 0
			}
			flag = regional && !flag
			joined = false
		}
		if cells+w > limit {
			break
		}
		if w > 0 && right > left {
			inside := cells+w > left && cells < right
			if inside != selected {
				if inside {
					result.WriteString("\x1b[7m")
				} else {
					result.WriteString(styleBefore)
				}
				selected = inside
			}
		}
		result.WriteRune(r)
		cells += w
	}
	if selected {
		result.WriteString(normal)
	}
	return result.String(), cells
}

func escape(text string) (int, bool) {
	if len(text) < 2 {
		return len(text), false
	}
	switch text[1] {
	case '[':
		sgr := true
		for i := 2; i < len(text); i++ {
			c := text[i]
			if c >= 0x40 && c <= 0x7e {
				return i + 1, sgr && c == 'm'
			}
			if (c < '0' || c > '9') && c != ';' && c != ':' {
				sgr = false
			}
		}
	case ']', 'P', '_', '^', 'X':
		for i := 2; i < len(text); i++ {
			if text[i] == 7 {
				return i + 1, false
			}
			if text[i] == 27 && i+1 < len(text) && text[i+1] == '\\' {
				return i + 2, false
			}
		}
	default:
		return 2, false
	}
	return len(text), false
}

func runeCells(r rune) int {
	switch {
	case r < 0x7f:
		return 1
	case unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) ||
		r >= 0x1f3fb && r <= 0x1f3ff:
		return 0
	case r >= 0x1100 && r <= 0x115f || r == 0x2329 || r == 0x232a ||
		r >= 0x2e80 && r <= 0xa4cf && r != 0x303f || r >= 0xac00 && r <= 0xd7a3 ||
		r >= 0xf900 && r <= 0xfaff || r >= 0xfe10 && r <= 0xfe19 || r >= 0xfe30 && r <= 0xfe6f ||
		r >= 0xff01 && r <= 0xff60 || r >= 0xffe0 && r <= 0xffe6 || r >= 0x1f1e6 && r <= 0x1f1ff ||
		r >= 0x1f300 && r <= 0x1faff || r >= 0x20000 && r <= 0x3fffd:
		return 2
	}
	return 1
}
