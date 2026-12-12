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
}
