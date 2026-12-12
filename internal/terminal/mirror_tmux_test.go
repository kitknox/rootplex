//go:build tmux

package terminal

import (
	"strings"
	"testing"
)

func TestControlRows(t *testing.T) {
	m := NewMirror()
	defer m.Close()
	if _, err := m.Feed(mirrorSnapshot(t, 6, 3, "top\r\n\x1b[31m1234567\x1b[m\r\nend")); err != nil {
		t.Fatal(err)
	}
	for _, styled := range []bool{false, true} {
		rows, wraps, history, err := m.ControlRows(false, styled)
		if err != nil || history != 1 || len(rows) != 4 || !wraps[1] || wraps[0] || wraps[2] ||
			!strings.Contains(rows[1], "123456") || !strings.Contains(rows[2], "7") || !strings.Contains(rows[3], "end") ||
			strings.Contains(rows[1], "\x1b[") != styled {
			t.Fatalf("styled=%v, rows=%q wraps=%v history=%d err=%v", styled, rows, wraps, history, err)
		}
	}
	if _, err := m.Feed([]byte("\x1b[?1049h\x1b[Happ")); err != nil {
		t.Fatal(err)
	}
	rows, _, h, err := m.ControlRows(false, false)
	if err != nil || h != 0 || len(rows) != 3 || !strings.HasPrefix(rows[0], "app") {
		t.Fatal(rows, h, err)
	}
	rows, _, h, err = m.ControlRows(true, false)
	if err != nil || h != 1 || len(rows) != 4 || !strings.HasPrefix(rows[0], "top") {
		t.Fatal(rows, h, err)
	}
	rows, _, h, err = m.ControlRows(false, false)
	if err != nil || h != 0 || len(rows) != 3 || !strings.HasPrefix(rows[0], "app") {
		t.Fatalf("reading primary changed live screen: %q, %d, %v", rows, h, err)
	}
}

func TestControlStateRestore(t *testing.T) {
	m := NewMirror()
	defer m.Close()
	if _, err := m.Feed(mirrorSnapshot(t, 24, 8, "\x1b[3g\x1b[5G\x1bH\x1b[15G\x1bH\x1b[3;6r\x1b[4;10H\x1b[?1004h")); err != nil {
		t.Fatal(err)
	}
	if err := m.SetControlCursorDefault(); err != nil {
		t.Fatal(err)
	}
	verify := func(want map[string]string) {
		t.Helper()
		state := m.ControlState()
		for key, value := range want {
			if v, ok := state[key]; !ok || v != value {
				t.Fatalf("want %s=%q, got %v", key, value, state)
			}
		}
	}
	write := func(data string) {
		t.Helper()
		if _, err := m.Feed([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	verify(map[string]string{"cursor_shape": "default", "cursor_x": "9", "cursor_y": "3", "pane_tabs": "4,14", "scroll_region_upper": "2", "scroll_region_lower": "5", "pane_private_modes": "7,25,1004"})
	for _, test := range []struct{ seq, shape string }{
		{"2", "block"}, {"6", "bar"}, {"4", "underline"}, {"0", "default"},
	} {
		write("\x1b[" + test.seq + " q")
		verify(map[string]string{"cursor_shape": test.shape})
	}
	write("\x1b[3g\x1b[r\x1b[3;7H\x1b[?1049h\x1b[1;5H\x1b[5 q")
	verify(map[string]string{"cursor_shape": "bar", "cursor_blinking": "1", "cursor_x": "4", "cursor_y": "0", "pane_tabs": "", "scroll_region_upper": "0", "scroll_region_lower": "7", "alternate_on": "1", "alternate_saved_x": "6", "alternate_saved_y": "2"})
	write("\x1b[?1049l")
	verify(map[string]string{"cursor_x": "6", "cursor_y": "2", "alternate_on": "0", "alternate_saved_x": "4294967295", "alternate_saved_y": "4294967295"})
}

func TestControlCursorInSnapshot(t *testing.T) {
	m := NewMirror()
	defer m.Close()
	if _, err := m.Feed(mirrorSnapshot(t, 40, 10, "\x1b[7;3H\x1b[?1049h\x1b[5 q")); err != nil {
		t.Fatal(err)
	}
	if err := m.SetControlCursorDefault(); err != nil {
		t.Fatal(err)
	}
	if state := m.ControlState(); state["cursor_shape"] != "bar" || state["alternate_saved_x"] != "2" || state["alternate_saved_y"] != "6" {
		t.Fatal(state)
	}
}

func TestControlPending(t *testing.T) {
	m := NewMirror()
	defer m.Close()
	for _, tt := range []struct {
		data []byte
		want string
	}{
		{mirrorSnapshot(t, 20, 5, "ok\x1b[38;2;10;"), "\x1b[38;2;10;"},
		{[]byte("20;"), "\x1b[38;2;10;20;"},
		{[]byte("30mred"), ""},
		{[]byte("\xcf"), "\xcf"},
		{[]byte("\x80"), ""},
	} {
		if _, err := m.Feed(tt.data); err != nil {
			t.Fatal(err)
		}
		got, err := m.ControlPending()
		if err != nil || string(got) != tt.want {
			t.Fatalf("pending %q, want %q (%v)", got, tt.want, err)
		}
	}
}

func TestControlPendingAfterCompleteSnapshot(t *testing.T) {
	m := NewMirror()
	defer m.Close()
	if _, err := m.Feed(mirrorSnapshot(t, 20, 5, "done")); err != nil {
		t.Fatal(err)
	}
	if data, err := m.ControlPending(); err != nil || len(data) != 0 {
		t.Fatalf("expected no pending bytes, got %q (%v)", data, err)
	}
	if _, err := m.Feed([]byte("\x1b[31")); err != nil {
		t.Fatal(err)
	}
	if data, err := m.ControlPending(); err != nil || string(data) != "\x1b[31" {
		t.Fatalf("expected partial color sequence, got %q (%v)", data, err)
	}
}
