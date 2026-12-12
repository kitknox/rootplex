package terminal

import (
	"bytes"
	"io"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

// Exercise the actual wire format without a PTY or a child process.
func mirrorSnapshot(t testing.TB, cols, rows int, text string) []byte {
	t.Helper()
	term := &Terminal{size: geometry{cols, rows, 8, 16}}
	if err := term.initVT(nil); err != nil {
		t.Fatal(err)
	}
	defer term.freeVT()
	term.feed([]byte(text))
	p, err := term.snapshot()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

var sgrSequence = regexp.MustCompile("\x1b\\[[0-9;:]*m")

func rowText(s string) string { return sgrSequence.ReplaceAllString(s, "") }

func TestMirrorSnapshot(t *testing.T) {
	snapshot := mirrorSnapshot(t, 12, 3, "one\x1b[38;2;10;20;")
	m := NewMirror()
	defer m.Close()
	for i := range len(snapshot) - 1 {
		if done, err := m.Feed(snapshot[i : i+1]); err != nil || done {
			t.Fatalf("chunk %d: %v %v", i, done, err)
		}
	}
	apc := []byte("\x1b_control\x1b\\")
	last := append([]byte{snapshot[len(snapshot)-1]}, apc...)
	rest, done, err := m.Snapshot(last)
	if err != nil || !done || !bytes.Equal(rest, apc) {
		t.Fatal(rest, done, err)
	}
	if done, err = m.Feed([]byte("30m界e\u0301")); !done || err != nil {
		t.Fatal(done, err)
	}
	f := m.Frame(0)
	if len(f.Rows) != 3 || f.CursorX != 6 || f.CursorY != 0 || !f.CursorVisible || f.Mouse || f.BracketedPaste || rowText(f.Rows[0]) != "one界e\u0301      " || !strings.Contains(f.Rows[0], "38;2;10;20;30m") {
		t.Fatalf("%+v", f)
	}
	if err = m.Resize(16, 4); err != nil {
		t.Fatal(err)
	}
	g := m.Frame(0)
	if len(g.Rows) != 4 || len(rowText(g.Rows[1])) != 16 {
		t.Fatalf("%+v", g)
	}
	m.Close()
	if _, err = m.Feed(nil); err != io.ErrClosedPipe {
		t.Fatal(err)
	}
	if len(m.Frame(0).Rows) != 0 {
		t.Error("paint after close")
	}
}

func TestMirrorHistory(t *testing.T) {
	m := NewMirror()
	defer m.Close()
	data := append(mirrorSnapshot(t, 8, 2, "1\r\n2\r\n3\r\n"), []byte("4\x1b[?1002h\x1b[?2004h")...)
	if done, err := m.Feed(data); err != nil || !done {
		t.Fatal(done, err)
	}
	live := m.Frame(0)
	if live.Scrollback != 2 || !live.Mouse || !live.BracketedPaste || live.Rows[0] != "3       " || live.Rows[1] != "4       " {
		t.Fatal(live)
	}
	top := m.Frame(63)
	if top.CursorVisible || top.Rows[0] != "1       " || top.Rows[1] != "2       " {
		t.Fatal(top)
	}
	if after := m.Frame(0); !reflect.DeepEqual(live, after) {
		t.Fatal(after, live)
	}
	if _, err := m.Feed([]byte("five\x1b[?25l")); err != nil {
		t.Fatal(err)
	}
	next := m.Frame(0)
	if next.CursorVisible || next.Rows[1] != "4five   " || live.Rows[1] != "4       " {
		t.Fatal(next, live)
	}
	if !reflect.DeepEqual(next, m.Frame(0)) {
		t.Fatal("cache changed stable row")
	}
}

func TestMirrorScrollTracksOutput(t *testing.T) {
	m := NewMirror()
	defer m.Close()
	if got := m.Scroll(); got != 0 {
		t.Fatalf("scroll before snapshot = %d", got)
	}
	if _, err := m.Feed(mirrorSnapshot(t, 8, 2, "1\r\n2\r\n3\r\n4")); err != nil {
		t.Fatal(err)
	}
	before := m.Frame(1)
	if got := m.Scroll(); got != 1 {
		t.Fatalf("scroll after wheel = %d", got)
	}
	if _, err := m.Feed([]byte("\r\n5\r\n6")); err != nil {
		t.Fatal(err)
	}
	if got := m.Scroll(); got != 3 {
		t.Fatalf("scroll after output = %d", got)
	}
	if after := m.Frame(m.Scroll()); !reflect.DeepEqual(before.Rows, after.Rows) {
		t.Fatalf("viewport moved from %q to %q", before.Rows, after.Rows)
	}
	m.Frame(0)
	if _, err := m.Feed([]byte("\r\n7")); err != nil {
		t.Fatal(err)
	}
	if got := m.Scroll(); got != 0 {
		t.Fatalf("scroll after returning to live view = %d", got)
	}
}

func TestMirrorSelectionText(t *testing.T) {
	m := NewMirror()
	defer m.Close()
	data := "zero\r\n\x1b[31mA界B\x1b[0m\r\nabcdefghijk\r\nlast"
	if _, err := m.Feed(mirrorSnapshot(t, 8, 2, data)); err != nil {
		t.Fatal(err)
	}
	before := m.Frame(2)
	for _, tc := range []struct {
		x1, y1, x2, y2 int
		want           string
	}{
		{0, -3, 7, 1, "zero\nA界B\nabcdefghijk\nlast"},
		{0, -2, 7, -2, "A界B"},
		{0, -2, 1, -2, "A界"},
		{2, -2, 2, -2, "界"},
		{3, -2, 2, -2, "界B"},
		{2, -1, 1, 0, "cdefghij"},
		{1, 0, 2, -1, "cdefghij"},
	} {
		got, err := m.SelectionText(tc.x1, tc.y1, tc.x2, tc.y2)
		if err != nil || got != tc.want {
			t.Errorf("SelectionText(%d,%d,%d,%d) = %q, %v, want %q", tc.x1, tc.y1, tc.x2, tc.y2, got, err, tc.want)
		}
	}
	if _, err := m.SelectionText(0, -4, 0, 0); err == nil {
		t.Error("accepted a selection before the start of history")
	}
	if m.Scroll() != 2 || !reflect.DeepEqual(before, m.Frame(2)) {
		t.Error("copy changed the viewport")
	}
}

func TestMirrorStyleAndSafety(t *testing.T) {
	m := NewMirror()
	defer m.Close()
	if _, err := m.Feed(mirrorSnapshot(t, 15, 2, "")); err != nil {
		t.Fatal(err)
	}
	seq := "\x1b]52;c;ZGF0YQ==\x07\x1b]8;;https://example.org\x1b\\\x1b[1;4:3;58;2;1;2;3mwide界\x1b]8;;\x1b\\\x1b[0;48;2;4;5;6m\x1b[K"
	if _, err := m.Feed([]byte(seq)); err != nil {
		t.Fatal(err)
	}
	f := m.Frame(0)
	for _, row := range f.Rows {
		if !utf8.ValidString(row) || strings.ContainsAny(rowText(row), "\x1b\n\r\x07") {
			t.Fatalf("unsafe text %q", row)
		}
	}
	for _, want := range []string{";1;4:3", "58;2;1;2;3", "48;2;4;5;6", "wide界"} {
		if !strings.Contains(f.Rows[0], want) {
			t.Fatalf("missing %q in %q", want, f.Rows[0])
		}
	}
}

func TestMirrorInvalidSnapshot(t *testing.T) {
	p := mirrorSnapshot(t, 80, 24, "some text")
	p[len(p)-1] ^= 0x20
	for _, data := range [][]byte{p, []byte("garbage"), []byte("GHOSTSNP\x01\x00\x01\x00\xff\xff\xff\xff\x00\x00\x00\x00")} {
		m := NewMirror()
		if done, err := m.Feed(data); err == nil || done {
			t.Fatal(done, err)
		}
		m.Close()
	}
}

func BenchmarkMirrorFrame(b *testing.B) {
	m := NewMirror()
	defer m.Close()
	if _, err := m.Feed(mirrorSnapshot(b, 160, 48, strings.Repeat("pane\r\n", 256))); err != nil {
		b.Fatal(err)
	}
	m.Frame(0)
	update := []byte("\r\x1b[3mstatus\x1b[0m   ")
	b.ReportAllocs()
	for b.Loop() {
		m.Feed(update)
		m.Frame(0)
	}
}
