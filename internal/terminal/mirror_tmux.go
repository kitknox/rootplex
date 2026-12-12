//go:build tmux

package terminal

/*
#include "vt.h"

static GhosttyResult rp_wraps(GhosttyTerminal term, bool *wraps, size_t count) {
    GhosttyPoint p = {.tag = GHOSTTY_POINT_TAG_SCREEN};
    for (size_t i = 0; i < count; ++i) {
        p.value.coordinate.y = i;
        GhosttyGridRef ref;
        GhosttyRow row;
        GhosttyResult r = ghostty_terminal_grid_ref(term, p, &ref);
        if (r != GHOSTTY_SUCCESS) return r;
        r = ghostty_grid_ref_row(&ref, &row);
        if (r != GHOSTTY_SUCCESS) return r;
        r = ghostty_row_get(row, GHOSTTY_ROW_DATA_WRAP, &wraps[i]);
        if (r != GHOSTTY_SUCCESS) return r;
    }
    return GHOSTTY_SUCCESS;
}
*/
import "C"

import (
	"errors"
	"strconv"
	"strings"
	"unsafe"
)

// ControlState reads the same local snapshot as the live output stream.
// Reading mode and cursor state must not move a viewport or write to the PTY.
func (m *Mirror) ControlState() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.term == nil {
		return nil
	}
	t := Terminal{vt: vt{term: m.term}}
	fields := map[string]string{}
	var x, y C.uint16_t
	C.ghostty_terminal_get(m.term, C.GHOSTTY_TERMINAL_DATA_CURSOR_X, unsafe.Pointer(&x))
	C.ghostty_terminal_get(m.term, C.GHOSTTY_TERMINAL_DATA_CURSOR_Y, unsafe.Pointer(&y))
	fields["cursor_x"] = strconv.Itoa(int(x))
	fields["cursor_y"] = strconv.Itoa(int(y))
	bar, _ := m.scrollbar()
	fields["history_size"] = strconv.Itoa(int(bar.total) - int(bar.len))
	flag := func(value bool) string {
		if value {
			return "1"
		}
		return "0"
	}
	fields["alternate_on"] = flag(t.alternate())
	fields["pane_title"], _ = t.metadata("title")["title"].(string)
	fields["pane_current_path"], _ = t.metadata("pwd")["pwd"].(string)
	for k, n := range map[string]int{"keypad_cursor_flag": 1, "origin_flag": 6, "wrap_flag": 7, "cursor_blinking": 12, "cursor_flag": 25, "keypad_flag": 66, "mouse_standard_flag": 1000, "mouse_button_flag": 1002, "mouse_all_flag": 1003, "mouse_utf8_flag": 1005, "mouse_sgr_flag": 1006, "bracket_paste_flag": 2004, "bracketed_paste": 2004} {
		fields[k] = flag(t.mode(n))
	}
	fields["mouse_any_flag"] = flag(t.mode(1000) || t.mode(1002) || t.mode(1003))
	fields["insert_flag"] = flag(bool(C.rp_mode(m.term, 4, true)))
	var modes []string
	for _, v := range modeNames {
		if !v.ansi && t.mode(int(v.n)) {
			modes = append(modes, strconv.Itoa(int(v.n)))
		}
	}
	fields["pane_private_modes"] = strings.Join(modes, ",")
	return fields
}

// ControlRows keeps physical grid indices intact until the caller has
// selected a capture range. A saved primary requires a disposable mirror.
func (m *Mirror) ControlRows(saved, styled bool) ([]string, []bool, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.term == nil {
		return nil, nil, 0, errors.New("pane is awaiting its initial snapshot")
	}
	t := Terminal{vt: vt{term: m.term}}
	if saved {
		if !t.alternate() {
			return nil, nil, 0, errors.New("the pane has no saved primary screen")
		}
		seq := []byte("\x18\x1b[?1049l\x1b[?1047l\x1b[?47l")
		C.ghostty_terminal_vt_write(m.term, cbytes(seq), C.size_t(len(seq)))
	}
	bar, err := m.scrollbar()
	if err != nil {
		return nil, nil, 0, err
	}
	args := object{}
	if styled {
		args["format"] = "vt"
	}
	text, err := t.format(args)
	if err != nil {
		return nil, nil, 0, err
	}
	if len(text) > 32<<20 || bar.total > 1<<20 {
		return nil, nil, 0, errors.New("pane capture is too large")
	}
	total := int(bar.total)
	rows := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(rows) < total {
		rows = append(rows, make([]string, total-len(rows))...)
	}
	wraps := make([]bool, total)
	if total > 0 {
		if err = check(C.rp_wraps(m.term, (*C.bool)(unsafe.Pointer(&wraps[0])), C.size_t(total))); err != nil {
			return nil, nil, 0, err
		}
	}
	return rows[:total], wraps, total - int(bar.len), nil
}
