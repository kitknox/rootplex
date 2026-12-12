package terminal

/*
#include "mirror.h"
*/
import "C"

import (
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"sync"
	"unsafe"
)

// Frame is an immutable view of the terminal. Row strings contain only
// printable UTF-8 and SGR, ready to draw at explicit cursor positions.
type Frame struct {
	Columns                              int
	Rows                                 []string
	CursorX, CursorY                     int
	CursorVisible, Mouse, BracketedPaste bool
	Scrollback                           int
}

type Mirror struct {
	mu      sync.Mutex
	screen  *C.rp_screen
	rows    []string
	term    C.GhosttyTerminal
	pending []byte
	offset  int
	err     error
}

func NewMirror() *Mirror { return &Mirror{} }

// Snapshot returns the unconsumed suffix of the final chunk so a stream
// parser can process control messages without touching opaque snapshot bytes.
func (m *Mirror) Snapshot(data []byte) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snapshotChunk(data)
}

func (m *Mirror) snapshotChunk(data []byte) ([]byte, bool, error) {
	if m.err != nil {
		return nil, false, m.err
	}
	if m.term != nil {
		return data, true, nil
	}
	// Inspect only v1 framing. Ghostty validates all checksums and state.
	// Keeping the next record offset makes single-byte fragments linear.
	const limit = 512 << 20
	fail := func(err error) ([]byte, bool, error) { m.err = err; m.pending = nil; return nil, false, err }
	if len(data) > limit-len(m.pending) {
		return fail(errors.New("terminal snapshot exceeds 512 MiB"))
	}
	m.pending = append(m.pending, data...)
	const header = "GHOSTSNP\x01\x00"
	if m.offset == 0 {
		n := min(len(header), len(m.pending))
		if string(m.pending[:n]) != header[:n] {
			return fail(errors.New("invalid or unsupported terminal snapshot"))
		}
		if n < len(header) {
			return nil, false, nil
		}
		m.offset = n
	}
	for m.offset+10 <= len(m.pending) {
		rec := m.pending[m.offset:]
		n := int(binary.LittleEndian.Uint32(rec[2:6]))
		if n > limit-m.offset-10 {
			return fail(errors.New("invalid snapshot record length"))
		}
		if len(rec) < 10+n {
			break
		}
		m.offset += 10 + n
		if binary.LittleEndian.Uint16(rec[:2]) != 6 {
			continue
		}
		var term C.GhosttyTerminal
		if err := check(C.rp_decode(&term, cbytes(m.pending), C.size_t(m.offset))); err != nil {
			return fail(err)
		}
		m.term = term
		rest := data[len(data)-(len(m.pending)-m.offset):]
		m.pending = nil
		return rest, true, nil
	}
	return nil, false, nil
}

// Feed accepts snapshot chunks followed by ordinary PTY output.
func (m *Mirror) Feed(data []byte) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, done, err := m.snapshotChunk(data)
	if err == nil && len(p) > 0 {
		C.ghostty_terminal_vt_write(m.term, cbytes(p), C.size_t(len(p)))
	}
	return done, err
}

func (m *Mirror) Resize(cols, rows int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	if m.term == nil {
		return errors.New("waiting for terminal snapshot")
	}
	if cols <= 0 || cols > 65535 || rows <= 0 || rows > 65535 || rows*cols > 4<<20 {
		return errors.New("invalid mirror size")
	}
	return check(C.ghostty_terminal_resize(m.term, C.uint16_t(cols), C.uint16_t(rows), 8, 16))
}

func (m *Mirror) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.screen != nil {
		C.rp_screen_free(m.screen)
		m.screen = nil
		m.rows = nil
	}
	if m.term != nil {
		C.ghostty_terminal_free(m.term)
		m.term = nil
	}
	m.pending = nil
	m.err = io.ErrClosedPipe
}

func (m *Mirror) scrollbar() (C.GhosttyTerminalScrollbar, error) {
	var bar C.GhosttyTerminalScrollbar
	if m.err != nil {
		return bar, m.err
	}
	if m.term == nil {
		return bar, errors.New("waiting for terminal snapshot")
	}
	err := check(C.ghostty_terminal_get(m.term, C.GHOSTTY_TERMINAL_DATA_SCROLLBAR, unsafe.Pointer(&bar)))
	return bar, err
}

// Scroll returns the current distance above the live screen, in rows.
// Ghostty keeps the viewport anchored in history as output arrives, so
// the distance can grow between calls to Frame.
func (m *Mirror) Scroll() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	bar, _ := m.scrollbar()
	return max(0, int(bar.total)-int(bar.len)-int(bar.offset))
}

// SelectionText copies the inclusive range between two cells as plain text.
// Rows are relative to the top of the live screen, with negative rows in
// scrollback. Reading the range leaves the current viewport untouched.
func (m *Mirror) SelectionText(x1, y1, x2, y2 int) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	bar, err := m.scrollbar()
	if err != nil {
		return "", err
	}
	history := int(bar.total) - int(bar.len)
	if min(x1, x2) < 0 || max(x1, x2) > 65535 || min(y1, y2) < -history || max(y1, y2) >= int(bar.len) {
		return "", errors.New("selection outside terminal")
	}
	var p *C.uint8_t
	var n C.size_t
	if err := check(C.rp_selection_text(m.term, C.uint16_t(x1), C.uint32_t(y1+history), C.uint16_t(x2), C.uint32_t(y2+history), &p, &n)); err != nil {
		return "", err
	}
	defer C.ghostty_free(nil, p, n)
	return C.GoStringN((*C.char)(unsafe.Pointer(p)), C.int(n)), nil
}

// Frame displays scroll rows above the live screen. The row cache reuses
// strings for clean rows, and a returned frame stays valid after Close.
func (m *Mirror) Frame(scroll int) Frame {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.term == nil {
		return Frame{}
	}
	if m.screen == nil {
		m.screen = C.rp_screen_new()
	}
	s := m.screen
	if s == nil || C.rp_paint(s, m.term, C.size_t(max(0, scroll))) != C.GHOSTTY_SUCCESS {
		return Frame{}
	}
	if len(m.rows) != int(s.rows) {
		m.rows = make([]string, int(s.rows))
	}
	p := unsafe.Slice((*byte)(unsafe.Pointer(s.output.ptr)), int(s.output.len))
	for _, r := range unsafe.Slice(s.changed, int(s.count)) {
		m.rows[r.y] = string(p[r.offset : r.offset+r.length])
	}
	return Frame{Columns: int(s.cols), Rows: slices.Clone(m.rows), CursorX: int(s.cursor_x), CursorY: int(s.cursor_y), CursorVisible: bool(s.cursor_visible), Mouse: bool(s.mouse), BracketedPaste: bool(s.paste), Scrollback: int(s.history)}
}
