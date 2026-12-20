package terminal

/*
#include <stdlib.h>
#include "vt.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unsafe"

	"github.com/kitknox/rootplex/internal/wire"
)

// Ghostty's C ABI assigns consecutive key numbers to these W3C keys.
// The letter keys use the protocol "key_a" spelling.
var keys = strings.Fields(`
unidentified backquote backslash bracket_left bracket_right comma digit_0 digit_1 digit_2
digit_3 digit_4 digit_5 digit_6 digit_7 digit_8 digit_9 equal intl_backslash intl_ro
intl_yen key_a key_b key_c key_d key_e key_f key_g key_h key_i key_j key_k key_l key_m
key_n key_o key_p key_q key_r key_s key_t key_u key_v key_w key_x key_y key_z minus period
quote semicolon slash alt_left alt_right backspace caps_lock context_menu control_left
control_right enter meta_left meta_right shift_left shift_right space tab convert
kana_mode non_convert delete end help home insert page_down page_up arrow_down arrow_left
arrow_right arrow_up num_lock numpad_0 numpad_1 numpad_2 numpad_3 numpad_4 numpad_5
numpad_6 numpad_7 numpad_8 numpad_9 numpad_add numpad_backspace numpad_clear
numpad_clear_entry numpad_comma numpad_decimal numpad_divide numpad_enter numpad_equal
numpad_memory_add numpad_memory_clear numpad_memory_recall numpad_memory_store
numpad_memory_subtract numpad_multiply numpad_paren_left numpad_paren_right
numpad_subtract numpad_separator numpad_up numpad_down numpad_right numpad_left
numpad_begin numpad_home numpad_end numpad_insert numpad_delete numpad_page_up
numpad_page_down escape f1 f2 f3 f4 f5 f6 f7 f8 f9 f10 f11 f12 f13 f14 f15 f16 f17 f18 f19
f20 f21 f22 f23 f24 f25 fn fn_lock print_screen scroll_lock pause browser_back
browser_favorites browser_forward browser_home browser_refresh browser_search browser_stop
eject launch_app_1 launch_app_2 launch_mail media_play_pause media_select media_stop
media_track_next media_track_previous power sleep audio_volume_down audio_volume_mute
audio_volume_up wake_up copy cut paste
`)

func modifiers(value any) (C.GhosttyMods, error) {
	if value == nil || value == "" {
		return 0, nil
	}
	names := []string{"shift", "ctrl", "alt", "super", "caps_lock", "num_lock", "shift_side", "ctrl_side", "alt_side", "super_side"}
	var mods C.GhosttyMods
	raw, _ := value.(string)
	for _, name := range strings.Split(raw, "+") {
		idx := slices.Index(names, name)
		if idx < 0 {
			return 0, fmt.Errorf("unknown modifier %q", name)
		}
		mods |= 1 << idx
	}
	return mods, nil
}

func (t *Terminal) key(p object) error { return t.encodeKey(p, t.queue) }

func (t *Terminal) encodeKey(p object, emit func([]byte) error) error {
	name, _ := p["key"].(string)
	idx := slices.Index(keys, name)
	if idx < 0 {
		return fmt.Errorf("unknown key %q", name)
	}
	mods, err := modifiers(p["mods"])
	if err != nil {
		return err
	}
	consumed, err := modifiers(p["consumed_mods"])
	if err != nil {
		return err
	}
	var action C.GhosttyKeyAction
	switch p["action"] {
	case nil, "press":
		action = C.GHOSTTY_KEY_ACTION_PRESS
	case "repeat":
		action = C.GHOSTTY_KEY_ACTION_REPEAT
	case "release":
		action = C.GHOSTTY_KEY_ACTION_RELEASE
	default:
		return errors.New("invalid key action")
	}
	var encoder C.GhosttyKeyEncoder
	if err = check(C.ghostty_key_encoder_new(nil, &encoder)); err != nil {
		return err
	}
	defer C.ghostty_key_encoder_free(encoder)
	C.ghostty_key_encoder_set_from_terminal(encoder, t.term)
	text, _ := p["text"].(string)
	data := C.CString(text)
	defer C.free(unsafe.Pointer(data))
	var event C.GhosttyKeyEvent
	if err = check(C.ghostty_key_event_new(nil, &event)); err != nil {
		return err
	}
	defer C.ghostty_key_event_free(event)
	C.ghostty_key_event_set_key(event, C.GhosttyKey(idx))
	C.ghostty_key_event_set_action(event, action)
	C.ghostty_key_event_set_mods(event, mods)
	C.ghostty_key_event_set_consumed_mods(event, consumed)
	C.ghostty_key_event_set_composing(event, C.bool(p["composing"] == true))
	code := num(p["unshifted_codepoint"])
	if code > 0x10ffff || code < 0 || code >= 0xd800 && code <= 0xdfff {
		return errors.New("invalid key codepoint")
	}
	C.ghostty_key_event_set_unshifted_codepoint(event, C.uint32_t(code))
	C.ghostty_key_event_set_utf8(event, C.GhosttyString{ptr: (*C.uint8_t)(unsafe.Pointer(data)), len: C.size_t(len(text))})
	buf := make([]byte, len(text)+128)
	var n C.size_t
	r := C.ghostty_key_encoder_encode(encoder, event, cbytes(buf), C.size_t(len(buf)), &n)
	if r == C.GHOSTTY_OUT_OF_SPACE && n <= 4<<20 {
		buf = make([]byte, n)
		r = C.ghostty_key_encoder_encode(encoder, event, cbytes(buf), C.size_t(len(buf)), &n)
	}
	if err = check(r); err != nil {
		return err
	}
	return emit(buf[:n])
}

func (t *Terminal) event(event object) error {
	p, ok := event["payload"].(object)
	if !ok {
		return errors.New("event needs an object payload")
	}
	switch event["type"] {
	case "key":
		return t.key(p)
	case "paste":
		text, ok := p["text"].(string)
		if !ok {
			return errors.New("paste needs text")
		}
		return t.encodePaste(text, t.queue)
	case "focus":
		seq := "\x1b[I"
		switch p["action"] {
		case "in":
		case "out":
			seq = "\x1b[O"
		default:
			return errors.New("invalid focus action")
		}
		if t.mode(1004) {
			return t.queue([]byte(seq))
		}
		return nil
	case "mouse", "wheel":
		return t.mouse(p, event["type"] == "wheel")
	default:
		return errors.New("unsupported event")
	}
}

var mouseButtons = []string{"", "left", "right", "middle", "four", "five", "six", "seven", "eight", "nine", "ten", "eleven"}

func mouseNumber(v any) (float64, error) {
	switch x := v.(type) {
	case nil:
		return 0, nil
	case int:
		return float64(x), nil
	case float64:
		return x, nil
	default:
		return 0, errors.New("mouse coordinates and deltas must be numbers")
	}
}

// A wheel event represents one step on its dominant axis. Positive
// deltas move down or right. Trackpads can send fractional deltas.
func wheelButton(p object) (int, error) {
	x, err := mouseNumber(p["delta_x"])
	if err != nil {
		return 0, err
	}
	y, err := mouseNumber(p["delta_y"])
	if err != nil {
		return 0, err
	}
	if math.Abs(x) > math.Abs(y) {
		if x < 0 {
			return C.GHOSTTY_MOUSE_BUTTON_SIX, nil
		}
		return C.GHOSTTY_MOUSE_BUTTON_SEVEN, nil
	}
	if y < 0 {
		return C.GHOSTTY_MOUSE_BUTTON_FOUR, nil
	}
	if y > 0 {
		return C.GHOSTTY_MOUSE_BUTTON_FIVE, nil
	}
	return 0, nil
}

func (g geometry) mousePosition(p object) (C.GhosttyMousePosition, error) {
	var pos C.GhosttyMousePosition
	pixel := p["pixel"] != nil
	if pixel {
		var ok bool
		p, ok = p["pixel"].(object)
		if !ok {
			return pos, errors.New("mouse pixel must be an object")
		}
	}
	x, err := mouseNumber(p["x"])
	if err != nil || x != math.Trunc(x) {
		return pos, errors.New("mouse x must be an integer")
	}
	y, err := mouseNumber(p["y"])
	if err != nil || y != math.Trunc(y) {
		return pos, errors.New("mouse y must be an integer")
	}
	// The wire uses zero-based cells, with an optional exact pixel
	// position. Ghostty expects surface pixels for every reporting mode.
	if !pixel {
		x = x*float64(g.width) + float64(g.width/2)
		y = y*float64(g.height) + float64(g.height/2)
	}
	// Keep off-screen positions representable for release/drag clipping.
	pos.x = C.float(max(-1, min(x, float64(g.cols*g.width+1))))
	pos.y = C.float(max(-1, min(y, float64(g.rows*g.height+1))))
	return pos, nil
}

func (t *Terminal) mouse(p object, wheel bool) error {
	mods, err := modifiers(p["mods"])
	if err != nil {
		return err
	}
	var action C.GhosttyMouseAction
	switch p["action"] {
	case "motion":
		action = C.GHOSTTY_MOUSE_ACTION_MOTION
	case "release":
		action = C.GHOSTTY_MOUSE_ACTION_RELEASE
	case nil, "press":
		action = C.GHOSTTY_MOUSE_ACTION_PRESS
	default:
		return errors.New("unknown mouse action")
	}
	name, _ := p["button"].(string)
	button := slices.Index(mouseButtons, name)
	if wheel {
		button, err = wheelButton(p)
		if err != nil || button == 0 {
			return err
		}
	} else if action == C.GHOSTTY_MOUSE_ACTION_MOTION && button <= 0 {
		buttons, ok := p["buttons"].(object)
		if !ok && p["buttons"] != nil {
			return errors.New("mouse buttons must be an object")
		}
		for i, key := range mouseButtons {
			if buttons[key] == true {
				button = i
				break
			}
		}
	} else if button <= 0 {
		return nil
	}
	pos, err := t.size.mousePosition(p)
	if err != nil {
		return err
	}
	enc := t.mouseEncoder
	if enc == nil {
		if err = check(C.ghostty_mouse_encoder_new(nil, &enc)); err != nil {
			return err
		}
		track := C.bool(true)
		C.ghostty_mouse_encoder_set(enc, C.GHOSTTY_MOUSE_ENCODER_OPT_TRACK_LAST_CELL, unsafe.Pointer(&track))
		t.mouseEncoder = enc
	}
	var event C.GhosttyMouseEvent
	if err = check(C.ghostty_mouse_event_new(nil, &event)); err != nil {
		return err
	}
	defer C.ghostty_mouse_event_free(event)
	C.ghostty_mouse_encoder_set_from_terminal(enc, t.term)
	s := t.size
	size := C.GhosttyMouseEncoderSize{size: C.sizeof_GhosttyMouseEncoderSize, screen_width: C.uint32_t(s.cols * s.width), screen_height: C.uint32_t(s.rows * s.height), cell_width: C.uint32_t(s.width), cell_height: C.uint32_t(s.height)}
	C.ghostty_mouse_encoder_set(enc, C.GHOSTTY_MOUSE_ENCODER_OPT_SIZE, unsafe.Pointer(&size))
	C.ghostty_mouse_event_set_action(event, action)
	C.ghostty_mouse_event_set_mods(event, mods)
	if button > 0 {
		C.ghostty_mouse_event_set_button(event, C.GhosttyMouseButton(button))
	}
	C.ghostty_mouse_event_set_position(event, pos)
	buf := make([]byte, 128)
	var n C.size_t
	if err = check(C.ghostty_mouse_encoder_encode(enc, event, cbytes(buf), C.size_t(len(buf)), &n)); err != nil {
		return err
	}
	return t.queue(buf[:n])
}

func (t *Terminal) encodePaste(text string, emit func([]byte) error) error {
	data := []byte(text)
	buf := make([]byte, len(data)+12)
	var n C.size_t
	if err := check(C.ghostty_paste_encode((*C.char)(unsafe.Pointer(cbytes(data))), C.size_t(len(data)), C.bool(t.mode(2004)), cbytes(buf), C.size_t(len(buf)), &n)); err != nil {
		return err
	}
	return emit(buf[:n])
}

// Encode against one set of terminal modes. Nothing reaches the PTY if
// a later part is malformed or the queue refuses the combined write.
func (t *Terminal) inputParts(args object) (object, error) {
	parts, ok := args["parts"].([]any)
	if !ok && args["parts"] != nil {
		return nil, errors.New("invalid input parts")
	}
	var data []byte
	appendBytes := func(p []byte) error {
		if len(data)+len(p) > 4<<20 {
			return errors.New("terminal input too large")
		}
		data = append(data, p...)
		return nil
	}
	for _, item := range parts {
		part, _ := item.(object)
		count := 0
		for k, v := range part {
			if v == nil {
				continue
			}
			text, ok := v.(string)
			if !ok {
				return nil, errors.New("input part must contain a string")
			}
			count++
			var err error
			switch k {
			case "text":
				err = appendBytes([]byte(text))
			case "paste":
				err = t.encodePaste(text, appendBytes)
			case "key":
				for _, action := range []string{"press", "release"} {
					if err = t.encodeKey(wire.KeyEvent(text, action), appendBytes); err != nil {
						break
					}
				}
			default:
				return nil, errors.New("unknown input part")
			}
			if err != nil {
				return nil, err
			}
		}
		if count != 1 {
			return nil, errors.New("expected exactly one of text, paste or key")
		}
	}
	return object{"bytes_written": len(data)}, t.queue(data)
}
