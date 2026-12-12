package tui

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// Simulate every possible single read boundary and also the case where each
// input byte arrives separately. Grouping of ordinary keys may vary.
func splitInputs(t *testing.T, input string, check func([]Input)) {
	t.Helper()
	for width := 1; width <= len(input); width++ {
		var p inputParser
		var got []Input
		for from := 0; from < len(input); from += width {
			buf := []byte(input[from:min(len(input), from+width)])
			got = append(got, p.feed(buf, false)...)
			clear(buf)
		}
		if len(p.pending) != 0 || p.prefix || p.paste || p.discardMouse {
			t.Fatalf("width %d: unfinished state %+v", width, p)
		}
		for _, in := range got {
			if !utf8.Valid(in.Data) || !utf8.ValidString(in.Command) {
				t.Fatalf("width %d: split character in %+v", width, in)
			}
		}
		check(got)
	}
}

func TestCursorKeys(t *testing.T) {
	for suffix, key := range map[string]string{"A": "arrow_up", "B": "arrow_down", "C": "arrow_right", "D": "arrow_left", "H": "home", "F": "end"} {
		for _, prefix := range []string{"\x1b[", "\x1bO"} {
			splitInputs(t, prefix+suffix, func(got []Input) {
				if len(got) != 1 || cursorKey(string(got[0].Data)) != key {
					t.Fatalf("failed to recognize %q: %+v", key, got)
				}
			})
		}
	}
	for _, raw := range []string{"k", "\x1b[1;5A", "\x1bOP", "abc"} {
		if cursorKey(raw) != "" {
			t.Fatalf("incorrect cursor key %q", raw)
		}
	}
}

func TestPrefixCommands(t *testing.T) {
	splitInputs(t, "a\x02c\x02\x02\x02\x1b[A\x02\x1bOP\x02\x1b[1;5D\x02ä\x02\x1b🧭z", func(got []Input) {
		want := []Input{
			{Data: []byte("a")}, {Command: "prefix"}, {Command: "c"},
			{Command: "prefix"}, {Data: []byte{2}},
			{Command: "prefix"}, {Command: "\x1b[A"},
			{Command: "prefix"}, {Command: "\x1bOP"},
			{Command: "prefix"}, {Command: "\x1b[1;5D"},
			{Command: "prefix"}, {Command: "ä"},
			{Command: "prefix"}, {Command: "\x1b🧭"},
			{Data: []byte("z")},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("events = %+v", got)
		}
	})
}

func TestMouseAndFocus(t *testing.T) {
	splitInputs(t, "\x02\x1b[I\x1b[<0;1;2M\x1b[<62;90;30M\x1b[<2;90;30m\x1b[<65;3;11M\x1b[Od", func(got []Input) {
		want := []Input{
			{Command: "prefix"}, {Focus: "in"},
			{Mouse: &Mouse{X: 0, Y: 1}},
			{Mouse: &Mouse{Button: 2, X: 89, Y: 29, Drag: true, Ctrl: true, Shift: true, Alt: true}},
			{Mouse: &Mouse{Button: 2, X: 89, Y: 29, Release: true}},
			{Mouse: &Mouse{Button: 65, X: 2, Y: 10}},
			{Focus: "out"}, {Command: "d"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("events = %+v", got)
		}
	})
}

func TestMouseOutsideWindow(t *testing.T) {
	splitInputs(t, "\x1b[<0;2;3M\x1b[<32;0;2M\x1b[<0;-1;0m", func(got []Input) {
		want := []Input{
			{Mouse: &Mouse{X: 1, Y: 2}},
			{Mouse: &Mouse{X: 0, Y: 1, Drag: true}},
			{Mouse: &Mouse{X: 0, Y: 0, Release: true}},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("events = %+v", got)
		}
	})
}

func TestMouseMalformedReports(t *testing.T) {
	bad := "\x1b[<0;0;1M\x1b[<22;3m\x1b[<300;1;1M\x1b[<0;" + strings.Repeat("9", 100) + ";1M\x1b[<32;5"
	splitInputs(t, "a"+bad+"\x1b[<65;4;6M\x02"+bad+"d", func(got []Input) {
		want := []Input{
			{Data: []byte("a")}, {Mouse: &Mouse{Button: 65, X: 3, Y: 5}},
			{Command: "prefix"}, {Command: "d"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("events = %+v", got)
		}
	})
}

func TestMouseBurst(t *testing.T) {
	const count = 2000
	wheel := "\x1b[<64;50;10M"
	drag := "\x1b[<32;50;10M"
	raw := []byte(strings.Repeat(wheel, count) + "\x1b[<0;50;10M" + strings.Repeat(drag, count) + "\x1b[<0;50;10m")
	var p inputParser
	var events []Input
	for len(raw) > 0 {
		n := min(len(raw), 16<<10)
		events = append(events, p.feed(raw[:n], false)...)
		raw = raw[n:]
	}
	if len(events) != 2*count+2 {
		t.Fatalf("got %d events", len(events))
	}
	for i, in := range events {
		want := Mouse{X: 49, Y: 9}
		switch {
		case i < count:
			want.Button = 64
		case i == len(events)-1:
			want.Release = true
		case i > count:
			want.Drag = true
		}
		if in.Mouse == nil || *in.Mouse != want {
			t.Fatalf("event %d: mouse %+v, want %+v", i, in.Mouse, want)
		}
	}
}

func TestPasteBoundaries(t *testing.T) {
	content := "résumé 🎻\x02d\x1b[<0;1;1M\x1b[O\x1b[20X\n"
	splitInputs(t, "\x02"+pasteStart+content+pasteEnd+"β", func(events []Input) {
		var body bytes.Buffer
		if len(events) < 3 || events[0].Command != "prefix" || string(events[len(events)-1].Data) != "β" {
			t.Fatalf("unexpected events: %+v", events)
		}
		for _, in := range events[1 : len(events)-1] {
			if !in.Paste || len(in.Data) == 0 {
				t.Fatalf("unexpected event during paste: %+v", in)
			}
			part := bytes.TrimPrefix(in.Data, []byte(pasteStart))
			body.Write(bytes.TrimSuffix(part, []byte(pasteEnd)))
		}
		if body.String() != content {
			t.Fatalf("changed paste: %q", body.String())
		}
	})
}

func TestPassthrough(t *testing.T) {
	raw := "普通の入力\x00\r\x03\t\x7f\x1b[A\x1b[Z\x1b[" + strings.Repeat("9", 100) + "u"
	splitInputs(t, raw, func(events []Input) {
		var stream bytes.Buffer
		for _, in := range events {
			stream.Write(in.Data)
		}
		if stream.String() != raw {
			t.Fatalf("changed ordinary input: %q", stream.String())
		}
	})
}

func TestEscapeTimeout(t *testing.T) {
	var p inputParser
	if got := p.feed([]byte("\x1b"), false); len(got) != 0 || !p.waitingEscape() {
		t.Fatal(got)
	}
	if got := p.feed(nil, true); len(got) != 1 || string(got[0].Data) != "\x1b" {
		t.Fatal(got)
	}
	p.feed([]byte("\x02\x1b"), false)
	if got := p.feed(nil, true); len(got) != 1 || got[0].Command != "\x1b" {
		t.Fatal(got)
	}
	if got := p.feed([]byte("\x1b[<32;"), false); len(got) != 0 || p.waitingEscape() {
		t.Fatal("timed escape inside mouse report", got)
	}
	if got := p.feed([]byte("1;3M"), false); len(got) != 1 || got[0].Mouse == nil || !got[0].Mouse.Drag {
		t.Fatal(got)
	}
	p.feed([]byte(pasteStart+"a\x1b"), false)
	if p.waitingEscape() {
		t.Fatal("timed escape inside paste")
	}
	if got := p.feed([]byte("[201~"), false); len(got) != 1 || string(got[0].Data) != pasteEnd {
		t.Fatal(got)
	}
}

func TestEventReader(t *testing.T) {
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(pair[0])
	defer unix.Close(pair[1])
	if err := unix.SetNonblock(pair[0], true); err != nil {
		t.Fatal(err)
	}
	tty := &TTY{fd: pair[0], done: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	events := make(chan Input)
	done := make(chan error, 1)
	go func() { done <- tty.ReadEvents(ctx, events) }()
	if _, err := unix.Write(pair[1], []byte("\x1b")); err != nil {
		t.Fatal(err)
	}
	select {
	case in := <-events:
		if string(in.Data) != "\x1b" {
			t.Fatal(in)
		}
	case <-time.After(time.Second):
		t.Fatal("lone escape not released")
	}
	if _, err := unix.Write(pair[1], []byte("text")); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("read did not stop")
	}
}

func TestWriterCancellation(t *testing.T) {
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(pair[0])
	defer unix.Close(pair[1])
	if err := unix.SetNonblock(pair[0], true); err != nil {
		t.Fatal(err)
	}
	tty := &TTY{fd: pair[0], done: make(chan struct{})}
	if _, err := io.WriteString(tty, "output"); err != nil {
		t.Fatal(err)
	}
	var buf [6]byte
	if _, err := unix.Read(pair[1], buf[:]); err != nil || string(buf[:]) != "output" {
		t.Fatal(err, buf)
	}
	close(tty.done)
	if n, err := io.WriteString(tty, "cancelled"); n != 0 || err == nil {
		t.Fatal(n, err)
	}
}

// Run only inside a disposable pseudo-terminal.
func TestDisposableTTY(t *testing.T) {
	if os.Getenv("ROOTPLEX_TEST_DISPOSABLE_TTY") != "1" {
		t.Skip("requires a dedicated pseudo-terminal")
	}
	fd, err := unix.Open("/dev/tty", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	old, err := unix.IoctlGetTermios(fd, getTermios)
	if err != nil {
		t.Fatal(err)
	}
	tty, err := OpenTTY()
	if err != nil {
		t.Fatal(err)
	}
	defer tty.Close()
	raw, err := unix.IoctlGetTermios(fd, getTermios)
	if err != nil || raw.Lflag&(unix.ISIG|unix.ECHO|unix.ICANON) != 0 {
		t.Fatal(err, raw)
	}
	if _, _, err := tty.Size(); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if n, err := tty.read(make([]byte, 16), 20*time.Millisecond); n != 0 || err != nil || time.Since(started) < 10*time.Millisecond {
		t.Fatalf("expected idle read to wait, n=%d err=%v waited=%v", n, err, time.Since(started))
	}
	done := make(chan error, 1)
	go func() { done <- tty.ReadEvents(t.Context(), make(chan Input)) }()
	time.Sleep(10 * time.Millisecond)
	if err := tty.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tty.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, os.ErrClosed) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("read still running after Close")
	}
	after, err := unix.IoctlGetTermios(fd, getTermios)
	if err != nil {
		t.Fatal(err)
	}
	// Darwin marks pending input for reprocessing when ICANON is restored.
	// This kernel-maintained status bit clears on the next input operation.
	old.Lflag &^= unix.PENDIN
	after.Lflag &^= unix.PENDIN
	if *old != *after {
		t.Fatal("restore failed", old, after)
	}
}
