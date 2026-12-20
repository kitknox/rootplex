package terminal

/*
#cgo CFLAGS: -I${SRCDIR}/../../.build/ghostty/include -DGHOSTTY_STATIC
#cgo LDFLAGS: ${SRCDIR}/../../.build/ghostty/lib/libghostty-vt.a
#cgo linux LDFLAGS: -lm
#include "vt.h"
*/
import "C"

import (
	"fmt"
	"runtime/cgo"
	"strconv"
	"strings"
	"time"
	"unsafe"
)

type vt struct {
	term               C.GhosttyTerminal
	handle             cgo.Handle
	mouseEncoder       C.GhosttyMouseEncoder
	pendingStatusClear bool
	progressActive     bool
}

func check(r C.GhosttyResult) error {
	if r != C.GHOSTTY_SUCCESS {
		return fmt.Errorf("libghostty-vt failed (%d)", r)
	}
	return nil
}

func cbytes(p []byte) *C.uint8_t {
	return (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(p)))
}

func str(s C.GhosttyString) string {
	return C.GoStringN((*C.char)(unsafe.Pointer(s.ptr)), C.int(s.len))
}

func (t *Terminal) initVT(snapshot []byte) error {
	var term C.GhosttyTerminal
	if len(snapshot) > 0 {
		if err := check(C.rp_decode(&term, cbytes(snapshot), C.size_t(len(snapshot)))); err != nil {
			return fmt.Errorf("decode snapshot: %w", err)
		}
	} else {
		if err := check(C.ghostty_terminal_new(nil, &term, C.uint16_t(t.size.cols), C.uint16_t(t.size.rows))); err != nil {
			return err
		}
	}
	handle := cgo.NewHandle(t)
	if err := check(C.rp_configure(term, C.uintptr_t(handle))); err != nil {
		handle.Delete()
		C.ghostty_terminal_free(term)
		return err
	}
	if len(snapshot) > 0 {
		var cols, rows C.uint16_t
		var width, height C.uint32_t
		C.ghostty_terminal_get(term, C.GHOSTTY_TERMINAL_DATA_COLS, unsafe.Pointer(&cols))
		C.ghostty_terminal_get(term, C.GHOSTTY_TERMINAL_DATA_ROWS, unsafe.Pointer(&rows))
		C.ghostty_terminal_get(term, C.GHOSTTY_TERMINAL_DATA_WIDTH_PX, unsafe.Pointer(&width))
		C.ghostty_terminal_get(term, C.GHOSTTY_TERMINAL_DATA_HEIGHT_PX, unsafe.Pointer(&height))
		t.size = geometry{int(cols), int(rows), max(1, int(width)/int(cols)), max(1, int(height)/int(rows))}
	}
	t.freeVT()
	t.vt = vt{term: term, handle: handle}
	return t.resizeVT(t.size)
}

func (t *Terminal) freeVT() {
	if t.term != nil {
		C.ghostty_mouse_encoder_free(t.mouseEncoder)
		C.ghostty_terminal_free(t.term)
		t.handle.Delete()
		t.vt = vt{}
	}
}

func (t *Terminal) snapshot() ([]byte, error) {
	var p *C.uint8_t
	var n C.size_t
	err := check(C.ghostty_snapshot_encode_alloc(t.term, nil, &p, &n))
	if err != nil {
		return nil, err
	}
	defer C.ghostty_free(nil, p, n)
	return C.GoBytes(unsafe.Pointer(p), C.int(n)), nil
}

func (t *Terminal) resizeVT(s geometry) error {
	return check(C.ghostty_terminal_resize(t.term, C.uint16_t(s.cols), C.uint16_t(s.rows), C.uint32_t(s.width), C.uint32_t(s.height)))
}

func (t *Terminal) feed(p []byte) {
	C.ghostty_terminal_vt_write(t.term, cbytes(p), C.size_t(len(p)))
	t.flushStatusClear()
	for sub := range t.subscribers {
		sub.send(p)
	}
}

func (t *Terminal) formatPoint(value any, end bool) (C.GhosttyGridRef, error) {
	var point C.GhosttyPoint
	var x C.uint16_t
	var y C.uint16_t
	var row C.uint32_t
	var ref C.GhosttyGridRef
	switch {
	case value == nil && !end:
		point.tag = C.GHOSTTY_POINT_TAG_SCREEN
	case value == nil || value == "cursor":
		point.tag = C.GHOSTTY_POINT_TAG_ACTIVE
		if value == nil {
			C.ghostty_terminal_get(t.term, C.GHOSTTY_TERMINAL_DATA_COLS, unsafe.Pointer(&x))
			C.ghostty_terminal_get(t.term, C.GHOSTTY_TERMINAL_DATA_ROWS, unsafe.Pointer(&y))
			x--
			y--
		} else {
			C.ghostty_terminal_get(t.term, C.GHOSTTY_TERMINAL_DATA_CURSOR_X, unsafe.Pointer(&x))
			C.ghostty_terminal_get(t.term, C.GHOSTTY_TERMINAL_DATA_CURSOR_Y, unsafe.Pointer(&y))
		}
		row = C.uint32_t(y)
	default:
		p, ok := value.(object)
		if !ok {
			return ref, fmt.Errorf("expected cursor or a grid point")
		}
		switch p["tag"] {
		case "active":
			point.tag = C.GHOSTTY_POINT_TAG_ACTIVE
		case "history":
			point.tag = C.GHOSTTY_POINT_TAG_HISTORY
		case "screen":
			point.tag = C.GHOSTTY_POINT_TAG_SCREEN
		default:
			return ref, fmt.Errorf("unknown grid point tag")
		}
		col, r := num(p["x"]), num(p["y"])
		if col < 0 || col > 65535 || r < 0 || r > 4294967295 {
			return ref, fmt.Errorf("invalid grid point")
		}
		x, row = C.uint16_t(col), C.uint32_t(r)
	}
	*(*C.GhosttyPointCoordinate)(unsafe.Pointer(&point.value)) = C.GhosttyPointCoordinate{x: x, y: row}
	if err := check(C.ghostty_terminal_grid_ref(t.term, point, &ref)); err != nil {
		return ref, err
	}
	return ref, nil
}

func (t *Terminal) format(args object) (string, error) {
	var format C.GhosttyFormatterFormat
	switch args["format"] {
	case nil, "", "text":
		format = C.GHOSTTY_FORMATTER_FORMAT_PLAIN
	case "vt":
		format = C.GHOSTTY_FORMATTER_FORMAT_VT
	case "html":
		format = C.GHOSTTY_FORMATTER_FORMAT_HTML
	default:
		return "", fmt.Errorf("invalid format")
	}
	var extras C.GhosttyFormatterExtras
	for i, name := range []string{"palette", "modes", "scrolling_region", "tabstops", "pwd", "keyboard", "cursor", "style", "hyperlink", "protection", "kitty_keyboard", "charsets"} {
		if args["extra_"+name] == true {
			extras |= 1 << i
		}
	}
	var p *C.uint8_t
	var n C.size_t
	var selection *C.GhosttySelection
	if area, ok := args["area"].(object); ok {
		from, err := t.formatPoint(area["from"], false)
		if err != nil {
			return "", err
		}
		to, err := t.formatPoint(area["to"], true)
		if err != nil {
			return "", err
		}
		selection = &C.GhosttySelection{start: from, end: to, rectangle: C.bool(area["rectangle"] == true)}
	}
	if err := check(C.rp_format(t.term, format, C.bool(args["trim"] == true), C.bool(args["unwrap"] == true), extras, selection, &p, &n)); err != nil {
		return "", err
	}
	defer C.ghostty_free(nil, p, n)
	return C.GoStringN((*C.char)(unsafe.Pointer(p)), C.int(n)), nil
}

func (t *Terminal) mode(n int) bool {
	return bool(C.rp_mode(t.term, C.uint16_t(n), false))
}

func (t *Terminal) alternate() bool {
	var screen C.GhosttyTerminalScreen
	C.ghostty_terminal_get(t.term, C.GHOSTTY_TERMINAL_DATA_ACTIVE_SCREEN, unsafe.Pointer(&screen))
	return screen == C.GHOSTTY_TERMINAL_SCREEN_ALTERNATE
}

func (t *Terminal) clear() {
	if t.alternate() {
		return
	}
	var x, y C.uint16_t
	C.ghostty_terminal_get(t.term, C.GHOSTTY_TERMINAL_DATA_CURSOR_X, unsafe.Pointer(&x))
	C.ghostty_terminal_get(t.term, C.GHOSTTY_TERMINAL_DATA_CURSOR_Y, unsafe.Pointer(&y))
	var seq string
	if y > 0 {
		seq = fmt.Sprintf("\x1b[%dS\x1b[%dA", y, y)
	}
	seq += "\x1b[3J"
	if t.size.rows > 1 {
		// Erase from row two so an edited command survives on both sides
		// of the cursor. Leave the application's saved cursor untouched.
		seq += fmt.Sprintf("\x1b[2;1H\x1b[J\x1b[1;%dH", int(x)+1)
	}
	t.feed([]byte(seq))
}

func (t *Terminal) metadata(key string) object {
	data := C.GhosttyTerminalData(C.GHOSTTY_TERMINAL_DATA_TITLE)
	if key == "pwd" {
		data = C.GHOSTTY_TERMINAL_DATA_PWD
	}
	var s C.GhosttyString
	C.ghostty_terminal_get(t.term, data, unsafe.Pointer(&s))
	m := object{key: str(s)}
	if owner := t.metaOwner[key]; owner != nil {
		m["owner"] = owner
	}
	return m
}

func fromHandle(h C.uintptr_t) *Terminal { return cgo.Handle(h).Value().(*Terminal) }

//export rp_reply
func rp_reply(h C.uintptr_t, data *C.uint8_t, n C.size_t) {
	_ = fromHandle(h).queue(C.GoBytes(unsafe.Pointer(data), C.int(n)))
}

//export rp_geometry
func rp_geometry(h C.uintptr_t) C.GhosttySizeReportSize {
	s := fromHandle(h).size
	return C.GhosttySizeReportSize{columns: C.uint16_t(s.cols), rows: C.uint16_t(s.rows), cell_width: C.uint32_t(s.width), cell_height: C.uint32_t(s.height)}
}

//export rp_light
func rp_light(h C.uintptr_t) C.bool { return C.bool(fromHandle(h).theme.light) }

//export rp_simple
func rp_simple(h C.uintptr_t, opt C.int) {
	t := fromHandle(h)
	if opt == C.GHOSTTY_TERMINAL_OPT_RESET {
		t.pendingStatusClear = false
		t.clearStatus("", "reset")
		clear(t.metaOwner)
		if t.mouseEncoder != nil {
			C.ghostty_mouse_encoder_reset(t.mouseEncoder)
		}
		return
	}
	t.flushStatusClear()
	switch opt {
	case C.GHOSTTY_TERMINAL_OPT_BELL:
		t.emit("bell", object{})
	case C.GHOSTTY_TERMINAL_OPT_TITLE_CHANGED, C.GHOSTTY_TERMINAL_OPT_PWD_CHANGED:
		key := "title"
		if opt == C.GHOSTTY_TERMINAL_OPT_PWD_CHANGED {
			key = "pwd"
		}
		t.metaOwner[key] = t.reporter()
		t.emit(key+"_changed", t.metadata(key))
	case C.GHOSTTY_TERMINAL_OPT_SEMANTIC_PROMPT:
		t.clearStatus("", "prompt")
	}
}

//export rp_notification
func rp_notification(h C.uintptr_t, title, body C.GhosttyString) {
	fromHandle(h).emit("desktop_notification", object{"title": str(title), "body": str(body)})
}

//export rp_progress
func rp_progress(h C.uintptr_t, state, progress C.int) {
	if state < 0 || state > 4 {
		return
	}
	t := fromHandle(h)
	// Ghostty also issues a remove on RIS with no progress to clear.
	if state == 0 && !t.progressActive {
		return
	}
	t.progressActive = state != 0
	m := object{"state": []string{"remove", "set", "error", "indeterminate", "pause"}[state]}
	if progress >= 0 {
		m["progress"] = int(progress)
	}
	t.emit("progress_report", m)
}

//export rp_status
func rp_status(h C.uintptr_t, r C.GhosttyTerminalProgramStatus) {
	if r.state > 5 || r.kind > 3 {
		return
	}
	t := fromHandle(h)
	t.flushStatusClear()
	if r.state == C.GHOSTTY_PROGRAM_STATUS_STATE_CLEAR {
		// RIS produces a synthetic clear-all immediately before its
		// reset callback. Defer that one clear until we know the reason.
		if r.id.len == 0 {
			t.pendingStatusClear = true
		} else {
			t.clearStatus(str(r.id), "clear")
		}
		return
	}
	m := object{"state": []string{"idle", "working", "done", "blocked", "error"}[r.state]}
	for k, v := range map[string]string{"app": str(r.app), "id": str(r.id), "title": str(r.title), "msg": str(r.message), "kind": []string{"", "permission", "question", "auth"}[r.kind]} {
		if v != "" {
			m[k] = v
		}
	}
	if r.progress >= 0 {
		m["progress"] = int(r.progress)
	}
	t.setStatus(str(r.id), m)
}

//export rp_clipboard
func rp_clipboard(h C.uintptr_t, s C.GhosttyString) {
	t := fromHandle(h)
	text := str(s)
	id := t.clips.save(text, time.Minute)
	m := object{"id": id, "bytes": len(text)}
	if len(text) <= 48<<10 {
		m["text"] = text
	}
	t.emit("clipboard_written", m)
}

//export rp_osc
func rp_osc(h C.uintptr_t, s C.GhosttyString) {
	t, seq := fromHandle(h), str(s)
	if dims, ok := strings.CutPrefix(seq, "9917;rootplex-simulator;"); ok {
		x, y, _ := strings.Cut(dims, ";")
		w, ew := strconv.ParseUint(x, 10, 16)
		h, eh := strconv.ParseUint(y, 10, 16)
		if ew == nil && eh == nil && w > 0 && h > 0 {
			t.emit("simulator_display", object{"aspect": float64(w) / float64(h)})
		}
		return
	}
	t.programResume(seq)
}

var modeNames = []struct {
	name string
	n    uint16
	ansi bool
}{
	{"disable_keyboard", 2, true},
	{"insert", 4, true},
	{"send_receive_mode", 12, true},
	{"linefeed", 20, true},
	{"cursor_keys", 1, false},
	{"132_column", 3, false},
	{"slow_scroll", 4, false},
	{"reverse_colors", 5, false},
	{"origin", 6, false},
	{"wraparound", 7, false},
	{"autorepeat", 8, false},
	{"mouse_event_x10", 9, false},
	{"cursor_blinking", 12, false},
	{"cursor_visible", 25, false},
	{"enable_mode_3", 40, false},
	{"reverse_wrap", 45, false},
	{"alt_screen_legacy", 47, false},
	{"keypad_keys", 66, false},
	{"backarrow_key_mode", 67, false},
	{"enable_left_and_right_margin", 69, false},
	{"mouse_event_normal", 1000, false},
	{"mouse_event_button", 1002, false},
	{"mouse_event_any", 1003, false},
	{"focus_event", 1004, false},
	{"mouse_format_utf8", 1005, false},
	{"mouse_format_sgr", 1006, false},
	{"mouse_alternate_scroll", 1007, false},
	{"mouse_format_urxvt", 1015, false},
	{"mouse_format_sgr_pixels", 1016, false},
	{"ignore_keypad_with_numlock", 1035, false},
	{"alt_esc_prefix", 1036, false},
	{"alt_sends_escape", 1039, false},
	{"reverse_wrap_extended", 1045, false},
	{"alt_screen", 1047, false},
	{"save_cursor", 1048, false},
	{"alt_screen_save_cursor_clear_enter", 1049, false},
	{"bracketed_paste", 2004, false},
	{"synchronized_output", 2026, false},
	{"grapheme_cluster", 2027, false},
	{"report_color_scheme", 2031, false},
	{"report_visibility", 2033, false},
	{"in_band_size_reports", 2048, false},
	{"kitty_paste_events", 5522, false},
	{"win32_input", 9001, false},
}

func (t *Terminal) modes() object {
	screen := "primary"
	if t.alternate() {
		screen = "alternate"
	}
	var defaults C.GhosttyTerminal
	C.ghostty_terminal_new(nil, &defaults, 80, 24)
	defer C.ghostty_terminal_free(defaults)
	modes := make([]object, 0, len(modeNames))
	for _, mode := range modeNames {
		n, ansi := C.uint16_t(mode.n), C.bool(mode.ansi)
		r := object{"name": mode.name, "number": mode.n, "set": bool(C.rp_mode(t.term, n, ansi))}
		if mode.ansi {
			r["ansi"] = true
		}
		if defaults != nil && bool(C.rp_mode(defaults, n, ansi)) {
			r["default"] = true
		}
		modes = append(modes, r)
	}
	return object{"screen": screen, "modes": modes}
}

// Cancel partial sequences inherited from the old program. Keep normal-screen
// history, leave the alternate screen and restore the mode defaults before a
// resumed process starts writing to the pane.
func (t *Terminal) resetForResume() {
	t.feed([]byte("\x18"))
	// Only 1049 saves the primary cursor. Resetting it unconditionally
	// restores a stale cursor (or homes it) even on the primary screen.
	legacy := false
	if t.alternate() {
		if t.mode(1049) {
			t.feed([]byte("\x1b[?1049l"))
		} else {
			legacy = true
			t.feed([]byte("\x1b[?1047l\x1b[?47l"))
		}
	}
	t.feed([]byte("\x1b[!p\x1b[0m\x1b[=0u"))
	var defaults C.GhosttyTerminal
	if C.ghostty_terminal_new(nil, &defaults, 80, 24) != C.GHOSTTY_SUCCESS {
		return
	}
	defer C.ghostty_terminal_free(defaults)
	for _, m := range modeNames {
		n, a := C.uint16_t(m.n), C.bool(m.ansi)
		cfg := C.GhosttyTerminalModeConfig{mode: C.ghostty_mode_new(n, a), value: C.rp_mode(defaults, n, a)}
		if C.rp_mode(t.term, n, a) != cfg.value {
			C.ghostty_terminal_set(t.term, C.GHOSTTY_TERMINAL_OPT_MODE, unsafe.Pointer(&cfg))
		}
	}
	if legacy {
		// Modes 47 and 1047 copy the application's cursor onto the primary
		// screen. Start below its last text instead, scrolling if needed.
		if row := C.rp_last_text_row(t.term, C.int(t.size.rows)); row > 0 {
			t.feed([]byte(fmt.Sprintf("\x1b[%d;1H\r\n", row)))
		} else {
			t.feed([]byte("\x1b[H"))
		}
		return
	}
	var x C.uint16_t
	C.ghostty_terminal_get(t.term, C.GHOSTTY_TERMINAL_DATA_CURSOR_X, unsafe.Pointer(&x))
	if x > 0 {
		t.feed([]byte("\r\n"))
	}
}
