package layout

import (
	"slices"
	"testing"
	"time"
)

func TestPlacementLifecycle(t *testing.T) {
	var closed, invalidated, events []string
	attached := false
	m := &Model{
		Attached:   func(c, s string) bool { return attached },
		Close:      func(b *Block) { closed = append(closed, b.ID) },
		Invalidate: func(b *Block) { invalidated = append(invalidated, b.ID) },
		Emit:       func(sid, name string, p obj) { events = append(events, name) },
	}
	s := create(t, m, leaf("one"))
	other := create(t, m, leaf("two"))
	id := str(run(t, m, s, "session.new_block", obj{"flavor": "test.shell"}), "block_id")
	if s.Blocks[id].Owner != "" {
		t.Fatal("observer became owner")
	}
	attached = true
	w := s.Windows[0]
	bid := w.Focused
	run(t, m, s, "session.close_window", obj{"window_id": w.ID, "undoable": true})
	if !slices.Equal(invalidated, []string{bid}) || len(closed) > 0 {
		t.Fatalf("held pane %v closed %v", invalidated, closed)
	}
	m.Detach("me", s.ID)
	if !slices.Equal(closed, []string{bid}) {
		t.Fatal("pane survived detach")
	}
	if _, err := m.Call("me", "client.undo_close", nil); err == nil {
		t.Fatal("unexpected undo after detach")
	}
	run(t, m, s, "session.new_window", obj{"layout": leaf("three")})
	run(t, m, s, "session.destroy", obj{"undoable": true})
	events = nil
	run(t, m, nil, "client.undo_close", nil)
	if !slices.Equal(events, []string{"session_created", "session_moved"}) || m.Sessions[1] != other {
		t.Fatalf("restore order %v", events)
	}
	invalidated = nil
	bid = s.Windows[0].Focused
	run(t, m, s, "session.transfer_window", obj{"window_id": s.Windows[0].ID, "to_session_id": other.ID})
	if !slices.Equal(invalidated, []string{bid}) || other.Blocks[bid] == nil {
		t.Fatal("transfer did not revoke old subscriptions")
	}
}

func TestFocusAndZoomAfterMove(t *testing.T) {
	m := &Model{}
	s := create(t, m, pair(leaf("one"), leaf("two")))
	w := s.Windows[0]
	ids := w.blocks()
	a, b := ids[0], ids[1]
	run(t, m, s, "session.zoom_block", obj{"block_id": a, "zoom": true})
	run(t, m, s, "session.move_block", obj{"block_id": a, "anchor_block_id": b, "side": "after"})
	if w.Zoomed != a || w.TiledZoomed != a {
		t.Fatal("moving within the layer lost zoom")
	}
	run(t, m, s, "session.new_window", obj{"layout": leaf("other"), "focus": false})
	w2 := s.Windows[1]
	c := w2.Focused
	run(t, m, s, "session.swap_blocks", obj{"block_id": c, "other_block_id": a})
	if s.Active != w2.ID || w2.Focused != a || w.Focused != c || w.Zoomed != "" || w.TiledZoomed != "" || w2.Zoomed != "" {
		t.Fatalf("focus or zoom after swap %+v %+v", w, w2)
	}
	if _, err := m.Call("me", "session.swap_blocks", obj{"session_id": s.ID, "block_id": a, "other_block_id": a}); err == nil {
		t.Fatal("self swap accepted")
	}
	run(t, m, s, "session.zoom_block", obj{"block_id": b, "zoom": false})
	if s.Active != w.ID || w.Focused != b {
		t.Fatal("unzoom did not focus named block")
	}
	run(t, m, s, "session.zoom_block", obj{"block_id": b, "zoom": true})
	run(t, m, s, "session.float_block", obj{"block_id": b, "bounds": []any{0., 0., .3, .8}})
	if w.Zoomed != "" || w.TiledZoomed != "" || w.Focused != b {
		t.Fatal("floating a tiled zoom kept stale zoom or lost focus")
	}
	run(t, m, s, "session.float_block", obj{"block_id": c, "bounds": []any{.6, 0., .3, .8}})
	run(t, m, s, "session.focus_direction", obj{"direction": "right"})
	if w.Focused != c {
		t.Fatal("navigation failed to cross floating layers")
	}
}

func TestHoldDuration(t *testing.T) {
	for _, test := range []struct{ seconds, expected int }{{0, 0}, {1, 1}, {100, 100}, {601, 600}, {-1, 0}} {
		if got := holdDuration(obj{"undoable_for_secs": float64(test.seconds)}); got != time.Duration(test.expected)*time.Second {
			t.Fatal(test, got)
		}
	}
}
