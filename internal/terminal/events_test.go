package terminal

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

func TestPointerInput(t *testing.T) {
	term := &Terminal{size: geometry{80, 24, 8, 16}, input: make(chan []byte, 1)}
	if err := term.initVT(nil); err != nil {
		t.Fatal(err)
	}
	defer term.freeVT()
	check := func(kind string, payload object, want string) {
		t.Helper()
		call(t, term, "event", object{"type": kind, "payload": payload})
		var got string
		select {
		case p := <-term.input:
			got = string(p)
		default:
		}
		if got != want {
			t.Errorf("%s %v encoded as %q, want %q", kind, payload, got, want)
		}
	}
	feed(term, "\x1b[?1002h\x1b[?1006h")
	check("mouse", object{"action": "press", "button": "left", "x": 10, "y": 4}, "\x1b[<0;11;5M")
	drag := object{"action": "motion", "buttons": object{"left": true}, "x": 12, "y": 6}
	check("mouse", drag, "\x1b[<32;13;7M")
	check("mouse", drag, "")
	check("mouse", object{"action": "release", "button": "left", "x": 12, "y": 6}, "\x1b[<0;13;7m")
	check("mouse", object{"button": "right", "x": 80, "y": 3}, "")
	check("mouse", object{"button": "right", "pixel": object{"x": 23, "y": 36}}, "\x1b[<2;3;3M")
	check("wheel", object{"delta_y": -1, "x": 5, "y": 3}, "\x1b[<64;6;4M")
	check("wheel", object{"delta_y": 0.2, "mods": "ctrl"}, "\x1b[<81;1;1M")
	check("wheel", object{"delta_x": -2, "delta_y": 1}, "\x1b[<66;1;1M")
	check("wheel", object{"delta_x": 1}, "\x1b[<67;1;1M")
	check("wheel", object{"delta_x": -1, "delta_y": 1}, "\x1b[<65;1;1M")
	check("wheel", object{}, "")
	feed(term, "\x1b[?1016h")
	check("mouse", object{"button": "left", "x": 10, "y": 4}, "\x1b[<0;84;72M")
	for range 2 {
		check("mouse", object{"action": "motion", "pixel": object{"x": 33, "y": 50}, "button": "left"}, "\x1b[<32;33;50M")
	}
	for _, p := range []object{{"x": 1.5}, {"pixel": true}, {"pixel": object{"y": "invalid"}}} {
		p["button"] = "left"
		if _, err := term.Call("event", object{"type": "mouse", "payload": p}); err == nil {
			t.Errorf("accepted malformed mouse position %v", p)
		}
	}
}

func TestFormatSmallPages(t *testing.T) {
	var b blobStore
	for i := 1; i <= 5; i++ {
		page, err := b.formatted("🌵<&", 1)
		if err != nil || page["id"] != i || page["content"] != "🌵" || page["total"] != 6 || page["eof"] != nil {
			t.Fatal(page, err)
		}
	}
	if _, err := b.read(object{"id": 1}); !errors.Is(err, ErrNotFound) {
		t.Fatal("old page retained", err)
	}
	for offset, want := range map[int]string{1: "���", 2: "��", 3: "�"} {
		page, err := b.read(object{"id": 2, "offset": offset, "max_bytes": 3})
		if err != nil || page["data"] != want || page["eof"] != false || page["total"] != 6 {
			t.Fatal(page, err)
		}
	}
	for off, want := range map[int]string{0: "🌵", 4: "<", 5: "&", 6: "", 10: ""} {
		page, err := b.read(object{"id": 2, "offset": off, "max_bytes": 1})
		if err != nil || page["data"] != want || page["eof"] != (off >= 5) {
			t.Errorf("offset %d: %v %v", off, page, err)
		}
	}
	empty, err := b.formatted("", 1)
	if err != nil || empty["content"] != "" || empty["eof"] != true || empty["total"] != nil {
		t.Fatal(empty, err)
	}
}

func TestTerminalEventReasons(t *testing.T) {
	events := make(chan event, 16)
	term, err := Start(Options{Args: object{"shell": "none", "command": []string{"/bin/cat"}}, Emit: func(name string, data object) {
		if name != "process_changed" {
			events <- event{name, data}
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	next := func(name, field string, value any) object {
		t.Helper()
		select {
		case e := <-events:
			if e.name != name || e.payload[field] != value {
				t.Fatalf("got %+v, want %s %s=%v", e, name, field, value)
			}
			return e.payload
		case <-time.After(time.Second):
			t.Fatalf("missing %s", name)
			return nil
		}
	}
	feed(term, "\x1b]7501;state=working:id=a\a\x1b]7501;state=clear\a\x1b]7501;state=done:id=b\a\x1b]9;4;1;50\a\x1bc\x1bc")
	next("program_status_changed", "id", "a")
	next("program_status_removed", "reason", "clear")
	next("program_status_changed", "id", "b")
	next("progress_report", "progress", 50)
	next("progress_report", "state", "remove")
	next("program_status_removed", "reason", "reset")
	if len(call(t, term, "pwd", nil)) != 0 {
		t.Error("unset pwd should omit optional fields")
	}
	peer := object{"uid": 42}
	if _, err := term.CallFrom("viewer", peer, "resize", object{"columns": 80, "rows": 24}); err != nil {
		t.Fatal(err)
	}
	if p := next("size_changed", "owner", "viewer"); p["principal"].(object)["uid"] != 42 {
		t.Fatal("missing resize principal")
	}
	if call(t, term, "size", nil)["owner"] != nil {
		t.Fatal("resize implicitly took ownership")
	}
	term.SetOwner("viewer")
	if _, err := term.CallFrom("second", peer, "resize", object{"columns": 90, "rows": 32}); err != nil {
		t.Fatal(err)
	}
	term.SetOwner("second")
	if p := next("size_changed", "owner", "second"); p["principal"] != nil || p["columns"] != 90 {
		t.Fatal("deferred resize attributed to direct request", p)
	}
}

func TestThemeStreamKeepsOriginalValues(t *testing.T) {
	term := cat(t, nil)
	call(t, term, "set_theme", object{"background": "FFFFFF"})
	var last []byte
	cancel, err := term.Subscribe(1, "", func(data []byte) { last = data })
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if !bytes.Contains(last, []byte(`"background":"FFFFFF"`)) || bytes.Contains(last, []byte("scheme")) {
		t.Errorf("unexpected theme %q", last)
	}
}

func TestChildExitRetainsIdleStatus(t *testing.T) {
	exited := make(chan struct{})
	term, err := Start(Options{
		Args: object{"shell": "none", "command": []string{"/bin/cat"}, "exit": object{"on_completion": false}},
		Emit: func(name string, _ object) {
			if name == "child_exited" {
				close(exited)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	feed(term, "\x1b]7501;state=idle:id=app\a\x1b]7501;state=working:id=app/work\a")
	call(t, term, "write", object{"data": "\x04"})
	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		t.Fatal("terminal child still running")
	}
	if result := call(t, term, "write", object{"data": "late"}); result["bytes_written"] != 4 || term.queued.Load() != 0 {
		t.Fatal("late input retained", result)
	}
	if records := call(t, term, "program_status", nil)["records"].([]object); len(records) != 1 || records[0]["id"] != "app" {
		t.Fatal(records)
	}
	if info := call(t, term, "ports", nil); info["status"] != "unsupported" {
		t.Fatal(info)
	}
}
