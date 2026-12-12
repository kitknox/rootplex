//go:build tmux

package terminal

/*
#include "vt.h"

// A one-cell selection bounds the formatter work independently of history.
// Tab stops precede its content and scrolling margins follow it.
static GhosttyResult rp_layout_state(GhosttyTerminal term, uint8_t **out, size_t *len) {
    GhosttyPoint first = {.tag = GHOSTTY_POINT_TAG_ACTIVE};
    GhosttySelection selection = {0};
    GhosttyResult r = ghostty_terminal_grid_ref(term, first, &selection.start);
    if (r != GHOSTTY_SUCCESS) return r;
    selection.end = selection.start;
    GhosttyFormatter f = NULL;
    r = ghostty_formatter_terminal_new(NULL, &f, term);
    if (r != GHOSTTY_SUCCESS) return r;
    GhosttyFormatterFormat format = GHOSTTY_FORMATTER_FORMAT_VT;
    GhosttyFormatterExtras extras = GHOSTTY_FORMATTER_EXTRA_TABSTOPS | GHOSTTY_FORMATTER_EXTRA_SCROLLING_REGION;
    r = ghostty_formatter_set(f, GHOSTTY_FORMATTER_OPT_SELECTION, &selection);
    if (r == GHOSTTY_SUCCESS) r = ghostty_formatter_set(f, GHOSTTY_FORMATTER_OPT_EMIT, &format);
    if (r == GHOSTTY_SUCCESS) r = ghostty_formatter_set(f, GHOSTTY_FORMATTER_OPT_EXTRAS, &extras);
    if (r == GHOSTTY_SUCCESS) r = ghostty_formatter_format_alloc(f, NULL, out, len);
    ghostty_formatter_free(f);
    return r;
}

static GhosttyResult rp_cursor_style(GhosttyTerminal term, GhosttyCursorStyle *style) {
    GhosttyRenderState state = NULL;
    GhosttyResult r = ghostty_render_state_new(NULL, &state);
    if (r != GHOSTTY_SUCCESS) return r;
    r = ghostty_render_state_update(state, term);
    if (r == GHOSTTY_SUCCESS)
        r = ghostty_render_state_get(state, GHOSTTY_RENDER_STATE_DATA_CURSOR_VISUAL_STYLE, style);
    ghostty_render_state_free(state);
    return r;
}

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
	"regexp"
	"strconv"
	"strings"
	"unsafe"
)

// An application can explicitly choose a block, bar, or underline. Giving
// control mirrors a distinct default preserves DECSCUSR reset as "default"
// and lets the viewer apply its own cursor preference on attach.
func (m *Mirror) SetControlCursorDefault() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.term == nil {
		return errors.New("pane is awaiting its initial snapshot")
	}
	style := C.GhosttyCursorStyle(C.GHOSTTY_CURSOR_STYLE_BLOCK_HOLLOW)
	return check(C.ghostty_terminal_set(m.term, C.GHOSTTY_TERMINAL_OPT_DEFAULT_CURSOR_STYLE, unsafe.Pointer(&style)))
}

// ControlPending returns the partial VT sequence or UTF-8 codepoint that
// must precede the next output bytes when a viewer restores this pane.
func (m *Mirror) ControlPending() ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.term == nil {
		return nil, errors.New("pane is awaiting its initial snapshot")
	}
	var n C.size_t
	if r := C.ghostty_terminal_continuation_buf(m.term, nil, 0, &n); r != C.GHOSTTY_OUT_OF_SPACE {
		return nil, check(r)
	}
	if n > 32<<20 {
		return nil, errors.New("pane continuation is too large to capture")
	}
	buf := make([]byte, n)
	if err := check(C.ghostty_terminal_continuation_buf(m.term, cbytes(buf), n, &n)); err != nil {
		return nil, err
	}
	return buf[:n], nil
}

var (
	tabStop = regexp.MustCompile("\x1b\\[([0-9]+)G\x1bH")
	margins = regexp.MustCompile("\x1b\\[([0-9]+);([0-9]+)r")
)

func controlLayoutState(term C.GhosttyTerminal, fields map[string]string) {
	var p *C.uint8_t
	var n C.size_t
	if C.rp_layout_state(term, &p, &n) != C.GHOSTTY_SUCCESS {
		return
	}
	defer C.ghostty_free(nil, p, n)
	data := C.GoStringN((*C.char)(unsafe.Pointer(p)), C.int(n))
	before, after, ok := strings.Cut(data, "\x1b[H")
	if !ok || !strings.HasPrefix(before, "\x1b[3g") {
		return
	}
	cell := func(number string) string {
		i, _ := strconv.Atoi(number)
		return strconv.Itoa(max(0, i-1))
	}
	var stops []string
	for _, match := range tabStop.FindAllStringSubmatch(before, -1) {
		stops = append(stops, cell(match[1]))
	}
	fields["pane_tabs"] = strings.Join(stops, ",")
	var rows C.uint16_t
	C.ghostty_terminal_get(term, C.GHOSTTY_TERMINAL_DATA_ROWS, unsafe.Pointer(&rows))
	fields["scroll_region_upper"] = "0"
	fields["scroll_region_lower"] = strconv.Itoa(max(0, int(rows)-1))
	if region := margins.FindStringSubmatch(after); region != nil {
		fields["scroll_region_upper"] = cell(region[1])
		fields["scroll_region_lower"] = cell(region[2])
	}
}

func cursorPosition(term C.GhosttyTerminal) (string, string) {
	var x, y C.uint16_t
	C.ghostty_terminal_get(term, C.GHOSTTY_TERMINAL_DATA_CURSOR_X, unsafe.Pointer(&x))
	C.ghostty_terminal_get(term, C.GHOSTTY_TERMINAL_DATA_CURSOR_Y, unsafe.Pointer(&y))
	return strconv.Itoa(int(x)), strconv.Itoa(int(y))
}

// Leave the alternate screen on an isolated copy. This keeps the saved
// grid and cursor at the same stream offset as the visible application.
func primaryCopy(term C.GhosttyTerminal) (C.GhosttyTerminal, error) {
	var p *C.uint8_t
	var n C.size_t
	if err := check(C.ghostty_snapshot_encode_alloc(term, nil, &p, &n)); err != nil {
		return nil, err
	}
	defer C.ghostty_free(nil, p, n)
	var primary C.GhosttyTerminal
	if err := check(C.rp_decode(&primary, p, n)); err != nil {
		return nil, err
	}
	seq := []byte("\x18\x1b[?1049l\x1b[?1047l\x1b[?47l")
	C.ghostty_terminal_vt_write(primary, cbytes(seq), C.size_t(len(seq)))
	return primary, nil
}

// ControlState reads the same local snapshot as the live output stream.
// Reading mode and cursor state must not move a viewport or write to the PTY.
func (m *Mirror) ControlState(templates ...string) map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.term == nil {
		return nil
	}
	t := Terminal{vt: vt{term: m.term}}
	fields := map[string]string{}
	fields["cursor_x"], fields["cursor_y"] = cursorPosition(m.term)
	template := strings.Join(templates, "")
	want := func(field string) bool { return len(templates) == 0 || strings.Contains(template, field) }
	if want("pane_tabs") || want("scroll_region_") {
		controlLayoutState(m.term, fields)
	}
	if want("cursor_shape") {
		var style C.GhosttyCursorStyle
		if C.rp_cursor_style(m.term, &style) == C.GHOSTTY_SUCCESS {
			switch style {
			case C.GHOSTTY_CURSOR_STYLE_BLOCK:
				fields["cursor_shape"] = "block"
			case C.GHOSTTY_CURSOR_STYLE_BAR:
				fields["cursor_shape"] = "bar"
			case C.GHOSTTY_CURSOR_STYLE_UNDERLINE:
				fields["cursor_shape"] = "underline"
			default:
				fields["cursor_shape"] = "default"
			}
		}
	}
	bar, _ := m.scrollbar()
	fields["history_size"] = strconv.Itoa(int(bar.total) - int(bar.len))
	flag := func(value bool) string {
		if value {
			return "1"
		}
		return "0"
	}
	alternate := t.alternate()
	fields["alternate_on"] = flag(alternate)
	if !alternate {
		fields["alternate_saved_x"], fields["alternate_saved_y"] = "4294967295", "4294967295"
	}
	if alternate && (want("alternate_saved_") || want("history_size")) {
		if primary, err := primaryCopy(m.term); err == nil {
			defer C.ghostty_terminal_free(primary)
			fields["alternate_saved_x"], fields["alternate_saved_y"] = cursorPosition(primary)
			if info, err := (&Mirror{term: primary}).scrollbar(); err == nil {
				fields["history_size"] = strconv.Itoa(int(info.total) - int(info.len))
			}
		}
	}
	fields["pane_title"], _ = t.metadata("title")["title"].(string)
	fields["pane_current_path"], _ = t.metadata("pwd")["pwd"].(string)
	var modes []string
	for _, mode := range []struct {
		n    int
		name string
	}{
		{1, "keypad_cursor_flag"}, {6, "origin_flag"}, {7, "wrap_flag"},
		{12, "cursor_blinking"}, {25, "cursor_flag"},
		{1000, "mouse_standard_flag"}, {1002, "mouse_button_flag"}, {1003, "mouse_all_flag"},
		{1004, ""}, {1005, "mouse_utf8_flag"}, {1006, "mouse_sgr_flag"},
		{2004, "bracket_paste_flag"}, {2026, ""}, {2031, ""},
	} {
		on := t.mode(mode.n)
		if mode.name != "" {
			fields[mode.name] = flag(on)
		}
		if on {
			modes = append(modes, strconv.Itoa(mode.n))
		}
	}
	fields["bracketed_paste"] = fields["bracket_paste_flag"]
	fields["keypad_flag"] = flag(t.mode(66))
	fields["mouse_any_flag"] = flag(fields["mouse_standard_flag"] == "1" || fields["mouse_button_flag"] == "1" || fields["mouse_all_flag"] == "1")
	fields["insert_flag"] = flag(bool(C.rp_mode(m.term, 4, true)))
	fields["pane_private_modes"] = strings.Join(modes, ",")
	return fields
}

// ControlRows keeps physical grid indices intact until the caller has
// selected a capture range. A saved primary is read on a temporary copy.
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
		primary, err := primaryCopy(m.term)
		if err != nil {
			return nil, nil, 0, err
		}
		defer C.ghostty_terminal_free(primary)
		t.term = primary
	}
	bar, err := (&Mirror{term: t.term}).scrollbar()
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
		if err = check(C.rp_wraps(t.term, (*C.bool)(unsafe.Pointer(&wraps[0])), C.size_t(total))); err != nil {
			return nil, nil, 0, err
		}
	}
	return rows[:total], wraps, total - int(bar.len), nil
}
