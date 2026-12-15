package terminal

/*
#include "vt.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unsafe"
)

type geometry struct{ cols, rows, width, height int }
type request struct {
	geometry
	when time.Time
}
type theme struct {
	values  object
	light   bool
	colors  map[C.GhosttyTerminalOption]C.GhosttyColorRgb
	palette map[int]C.GhosttyColorRgb
}

func (g geometry) parse(args object) (geometry, error) {
	g.cols = num(args["columns"])
	g.rows = num(args["rows"])
	if args["cell_width_px"] != nil || args["cell_height_px"] != nil {
		g.width = num(args["cell_width_px"])
		g.height = num(args["cell_height_px"])
	}
	for _, n := range []int{g.cols, g.rows, g.width, g.height} {
		if n < 1 || n > 65535 {
			return g, errors.New("terminal dimensions must be 1 to 65535")
		}
	}
	if g.rows*g.cols > 4<<20 {
		return g, errors.New("terminal exceeds four million cells")
	}
	return g, nil
}

func (g geometry) message(owner string) object {
	return object{"cols": g.cols, "rows": g.rows, "cell_width_px": g.width, "cell_height_px": g.height, "owner": nullable(owner)}
}

func (t *Terminal) sizeInfo() object {
	desired := make([]object, 0, len(t.sizes))
	for client, r := range t.sizes {
		desired = append(desired, object{"client_id": nullable(client), "columns": r.cols, "rows": r.rows, "updated_at": r.when})
	}
	slices.SortFunc(desired, func(a, b object) int { return b["updated_at"].(time.Time).Compare(a["updated_at"].(time.Time)) })
	s := t.size
	return object{"columns": s.cols, "rows": s.rows, "cell_width_px": s.width, "cell_height_px": s.height, "owner": nullable(t.owner), "desired": desired}
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (t *Terminal) resize(client string, args, peer object) error {
	s, err := t.size.parse(args)
	if err != nil {
		return err
	}
	t.sizes[client] = request{s, time.Now().UTC()}
	if t.owner == "" || client == t.owner {
		return t.applySize(client, s, peer)
	}
	return nil
}

func (t *Terminal) applySize(client string, s geometry, peer object) error {
	prev := t.size
	if s != prev {
		t.size = s
		if err := t.resizeVT(s); err != nil {
			t.size = prev
			return err
		}
		if err := t.setWinsize(s); err != nil && t.lastExit == nil {
			t.size = prev
			_ = t.resizeVT(prev)
			return err
		}
	}
	// The control event identifies the client that applied the resize.
	// The stream reports the current owner, even if the pane is unowned.
	payload := object{"columns": s.cols, "rows": s.rows, "cell_width_px": s.width, "cell_height_px": s.height, "owner": nullable(client)}
	if peer != nil {
		payload["principal"] = peer
	}
	t.emit("size_changed", payload)
	t.broadcast("resize", s.message(t.owner))
	return nil
}

func (t *Terminal) SetOwner(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.owner == id || t.term == nil {
		return
	}
	t.owner = id
	if r, ok := t.sizes[id]; ok && r.geometry != t.size {
		_ = t.applySize(id, r.geometry, nil)
	}
	if th, ok := t.themes[id]; ok {
		t.applyTheme(th)
	}
}

func (t *Terminal) Forget(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.sizes, id)
	delete(t.themes, id)
	if t.owner == id {
		t.owner = ""
	}
}

func parseColor(s string) (C.GhosttyColorRgb, error) {
	raw := strings.TrimPrefix(s, "#")
	n, err := strconv.ParseUint(raw, 16, 24)
	if err != nil || len(raw) != 6 {
		return C.GhosttyColorRgb{}, fmt.Errorf("invalid color %q", s)
	}
	return C.GhosttyColorRgb{r: C.uint8_t(n >> 16), g: C.uint8_t(n >> 8), b: C.uint8_t(n)}, nil
}

var colorKeys = map[string]C.GhosttyTerminalOption{"foreground": C.GHOSTTY_TERMINAL_OPT_COLOR_FOREGROUND, "background": C.GHOSTTY_TERMINAL_OPT_COLOR_BACKGROUND, "cursor": C.GHOSTTY_TERMINAL_OPT_COLOR_CURSOR}

func parseTheme(m object) (theme, error) {
	th := theme{values: object{}, colors: map[C.GhosttyTerminalOption]C.GhosttyColorRgb{}, palette: map[int]C.GhosttyColorRgb{}}
	for name, key := range colorKeys {
		s, _ := m[name].(string)
		if s == "" {
			continue
		}
		c, err := parseColor(s)
		if err != nil {
			return th, err
		}
		th.colors[key] = c
		th.values[name] = s
	}
	palette, err := stringsOf(m["palette"])
	if err != nil {
		return th, err
	}
	for _, pair := range palette {
		index, s, _ := strings.Cut(pair, "=")
		n, err := strconv.Atoi(index)
		if err != nil || n < 0 || n > 255 {
			return th, errors.New("invalid palette index")
		}
		c, err := parseColor(s)
		if err != nil {
			return th, err
		}
		th.palette[n] = c
	}
	if len(palette) > 0 {
		th.values["palette"] = palette
	}
	switch m["scheme"] {
	case nil, "":
		c := th.colors[C.GHOSTTY_TERMINAL_OPT_COLOR_BACKGROUND]
		th.light = 299*int(c.r)+587*int(c.g)+114*int(c.b) > 127500
	case "light":
		th.light = true
	case "dark":
	default:
		return th, errors.New("invalid color scheme")
	}
	if scheme, _ := m["scheme"].(string); scheme != "" {
		th.values["scheme"] = scheme
	}
	return th, nil
}

func (t *Terminal) setTheme(client string, m object) error {
	th, err := parseTheme(m)
	if err != nil {
		return err
	}
	t.themes[client] = th
	if t.owner == "" || t.owner == client {
		t.applyTheme(th)
	}
	return nil
}

func (t *Terminal) applyTheme(th theme) {
	// Subscribers re-query default colors even on dark-to-dark changes.
	// Compare parsed colors so equivalent spellings and palette order do not matter.
	changed := t.theme.light != th.light || !maps.Equal(t.theme.colors, th.colors) ||
		!maps.Equal(t.theme.palette, th.palette)
	t.theme = th
	for _, opt := range colorKeys {
		if color, ok := th.colors[opt]; ok {
			C.ghostty_terminal_set(t.term, opt, unsafe.Pointer(&color))
		} else {
			C.ghostty_terminal_set(t.term, opt, nil)
		}
	}
	C.ghostty_terminal_set(t.term, C.GHOSTTY_TERMINAL_OPT_COLOR_PALETTE, nil)
	if len(th.palette) > 0 {
		var palette [256]C.GhosttyColorRgb
		C.ghostty_terminal_get(t.term, C.GHOSTTY_TERMINAL_DATA_COLOR_PALETTE_DEFAULT, unsafe.Pointer(&palette))
		for index, c := range th.palette {
			palette[index] = c
		}
		C.ghostty_terminal_set(t.term, C.GHOSTTY_TERMINAL_OPT_COLOR_PALETTE, unsafe.Pointer(&palette))
	}
	if changed && t.mode(2031) {
		code := 1
		if th.light {
			code = 2
		}
		_ = t.queue(fmt.Appendf(nil, "\x1b[?997;%dn", code))
	}
	t.broadcast("theme", th.values)
}
