package tui

import (
	"strings"
	"testing"

	"rootplex/internal/terminal"
)

func TestAttachOrigin(t *testing.T) {
	view, _ := layoutFixture(t)
	view["active_window_id"] = "test"
	// Check inactive windows too, before focus can bring the host into view.
	for _, tc := range []struct {
		host M
		want bool
	}{
		{nil, false},
		{M{"session_id": "host"}, true},
		{M{"session_id": "other"}, false},
		{M{"block_id": "b"}, true},
		{M{"session_id": "other", "block_id": "c"}, true},
		{M{"session_id": "host", "block_id": "moved"}, false},
	} {
		u := ui{host: tc.host}
		if got := u.containsHost("host", view); got != tc.want {
			t.Errorf("host %v: containsHost = %v, want %v", tc.host, got, tc.want)
		}
	}
}

func TestDragAcrossHistory(t *testing.T) {
	view, _ := layoutFixture(t)
	p := &paneStream{bid: "c", scroll: 3, paintedScroll: 3}
	rows := []string{"zero", "A\x1b[0;31m界\x1b[0mBCD", "last"}
	u := ui{
		screen: Layout(view, 81, 22),
		panes:  map[string]*paneStream{"c": p, "a": {bid: "a"}},
		frames: map[string]terminal.Frame{
			"c": {Columns: 40, Rows: rows, Scrollback: 100, Mouse: true},
			"a": {Mouse: true},
		},
		buffer: "previous",
	}
	mouse := func(m Mouse) {
		t.Helper()
		if err := u.handle(Input{Mouse: &m}); err != nil {
			t.Fatal(err)
		}
	}
	// The press lands on the second half of the wide glyph in pane c.
	mouse(Mouse{X: 43, Y: 7})
	mouse(Mouse{X: 41, Y: 7, Button: 65})
	mouse(Mouse{X: 2, Y: 7, Drag: true})
	if p.scroll != 3 || u.selection == nil || u.selection.end != (point{0, 1}) {
		t.Fatalf("lost capture: scroll %d, selection %+v", p.scroll, u.selection)
	}
	got := u.renderFrames()["c"].Rows[1]
	if !strings.Contains(got, "\x1b[7m界") || plainLine(got) != "A界BCD" || strings.Contains(rows[1], "\x1b[7m") {
		t.Fatalf("selection overlay %q, original %q", got, rows[1])
	}
	// A click without a selection preserves the last copy.
	mouse(Mouse{X: 43, Y: 7, Release: true})
	if u.selection != nil || u.buffer != "previous" {
		t.Fatal("click overwrote the copy buffer")
	}
	mouse(Mouse{X: 43, Y: 7})
	if err := u.handle(Input{Data: []byte("q")}); err != nil || u.selection != nil || p.scroll != 0 {
		t.Fatalf("q did not return to live view: %v", err)
	}
}

func TestDividerIgnoresDragWheel(t *testing.T) {
	view, _ := layoutFixture(t)
	u := ui{screen: Layout(view, 81, 22)}
	if err := u.mouse(Mouse{X: 40, Y: 4}); err != nil || u.drag == nil {
		t.Fatal("failed to capture divider")
	}
	if err := u.mouse(Mouse{X: 41, Y: 2, Button: 64}); err != nil || u.drag == nil {
		t.Fatal("wheel interrupted divider drag")
	}
}
