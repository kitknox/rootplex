package layout

import (
	"slices"
	"strings"
	"testing"
)

func TestFloatingPaneTraversalAndStacking(t *testing.T) {
	m := &Model{}
	s := create(t, m, leaf("base"))
	w := s.Window("")
	for _, name := range []string{"first", "second"} {
		run(t, m, s, "session.new_layer", obj{"layout": leaf(name), "bounds": Rect{.1, .1, .5, .5}})
	}
	order := w.blocks()
	for _, i := range []int{1, 2, 0} {
		run(t, m, s, "session.focus_next_pane", obj{"wrap": true})
		if w.Focused != order[i] || !slices.Equal(w.blocks(), order) {
			t.Fatalf("focus %q, stack %v, expected index %d of %v", w.Focused, w.blocks(), i, order)
		}
	}
	run(t, m, s, "session.focus_block", obj{"block_id": order[1]})
	if !slices.Equal(w.blocks(), order) {
		t.Fatal("focusing a block changed layer order")
	}
	run(t, m, s, "session.set_layer_state", obj{"layer_id": w.Layers[1].ID, "state": "normal", "focus": true})
	if w.Layers[2].Focused != order[1] {
		t.Fatal("explicitly activating a layer should bring it to the front")
	}
}

func TestAlwaysKeepAVisiblePane(t *testing.T) {
	m := &Model{}
	s := create(t, m, pair(leaf("a"), leaf("b")))
	w := s.Window("")
	for _, bid := range w.blocks() {
		run(t, m, s, "session.float_block", obj{"block_id": bid, "bounds": Rect{.1, .1, .5, .5}})
	}
	first, last := w.Layers[1], w.Layers[2]
	run(t, m, s, "session.set_layer_state", obj{"layer_id": first.ID, "state": "minimized"})
	rev := s.Revision
	_, err := m.Call("me", "session.set_layer_state", obj{"session_id": s.ID, "layer_id": last.ID, "state": "minimized"})
	if err == nil || s.Revision != rev || last.Minimized || w.Focused != last.Focused {
		t.Fatal("minimizing the last visible layer must fail atomically")
	}
	run(t, m, s, "block.close", obj{"block_id": last.Focused})
	if first.Minimized || w.Focused != first.Focused {
		t.Fatal("closing the last visible pane left the window unusable")
	}
}

func TestUndoAfterPlacementDisappears(t *testing.T) {
	for _, keepWindow := range []bool{true, false} {
		m := &Model{MaxWindows: 1}
		s := create(t, m, pair(pair(leaf("a"), leaf("b")), leaf("c")))
		w := s.Window("")
		ids := w.blocks()
		run(t, m, s, "block.close", obj{"block_id": ids[0], "undoable": true})
		if keepWindow {
			run(t, m, s, "block.close", obj{"block_id": ids[1]})
			if _, err := m.Call("me", "client.undo_close", nil); err == nil {
				t.Fatal("undo bypassed the window limit")
			}
			m.MaxWindows++
		} else {
			run(t, m, s, "session.close_window", nil)
		}
		r := run(t, m, nil, "client.undo_close", nil)
		if r["block_id"] != ids[0] || s.Active == w.ID || !slices.Equal(s.Window("").blocks(), ids[:1]) || s.Blocks[ids[0]].Owner != "me" {
			t.Fatal("undo failed to recover the held pane in a fresh window", r)
		}
		if keepWindow && !slices.Equal(w.blocks(), ids[2:]) {
			t.Fatal("undo disturbed the surviving layout")
		}
	}
}

func TestNamedZoomPublishesFocusFirst(t *testing.T) {
	var revisions []int
	m := &Model{Emit: func(_ string, name string, p obj) {
		if name == "session_view_changed" {
			revisions = append(revisions, p["revision"].(int))
		}
	}}
	s := create(t, m, pair(leaf("a"), leaf("b")))
	ids := s.Window("").blocks()
	run(t, m, s, "session.focus_block", obj{"block_id": ids[0]})
	for range 2 {
		run(t, m, s, "session.zoom_block", obj{"block_id": ids[1], "zoom": true})
	}
	if !slices.Equal(revisions, []int{2, 3}) || s.Window("").Zoomed != ids[1] {
		t.Fatal("expected separate focus and zoom revisions", revisions)
	}
	if r := run(t, m, nil, "focus_history.reverse", nil); r["block_id"] != ids[0] {
		t.Fatal("zoom duplicated the focus history")
	}
}

func TestCloseRestoresPreviousFocus(t *testing.T) {
	m := &Model{}
	s := create(t, m, pair(pair(leaf("a"), leaf("b")), pair(leaf("c"), leaf("d"))))
	w := s.Window("")
	ids := w.blocks()
	run(t, m, s, "session.focus_block", obj{"block_id": ids[2]})
	if r := run(t, m, s, "focus_history.reverse", nil); r["reversed"] != false {
		t.Fatal("implicit initial focus entered navigation history")
	}
	run(t, m, s, "block.close", obj{"block_id": ids[2]})
	if w.Focused != ids[1] {
		t.Fatal("without history the preceding pane should receive focus")
	}
	run(t, m, s, "session.focus_block", obj{"block_id": ids[0]})
	run(t, m, s, "session.focus_block", obj{"block_id": ids[3]})
	run(t, m, s, "session.detach_block", obj{"block_id": ids[3]})
	if w.Focused != ids[0] {
		t.Fatal("detach did not restore the most recently visited pane")
	}
	run(t, m, s, "session.new_window", obj{"layout": leaf("second")})
	run(t, m, s, "session.new_window", obj{"layout": leaf("third"), "focus": false})
	run(t, m, s, "session.close_window", nil)
	if s.Active != w.ID {
		t.Fatal("close did not return to the previously visited window")
	}
}

func TestLayoutInputDefaults(t *testing.T) {
	m := &Model{}
	s := create(t, m, leaf("  title  "))
	w := s.Window("")
	if s.Blocks[w.Focused].Label != "title" {
		t.Fatal("block label was not trimmed")
	}
	run(t, m, s, "session.set_label", obj{"label": "  " + strings.Repeat("é", 128) + "  "})
	run(t, m, s, "session.set_label", obj{"label": "   "})
	if s.Label != s.DefaultLabel {
		t.Fatal("blank label did not restore default")
	}
	if _, err := m.Call("me", "session.set_label", obj{"session_id": s.ID, "label": "line\nbreak"}); err == nil || s.Label != s.DefaultLabel {
		t.Fatal("accepted an embedded control character")
	}
	run(t, m, s, "session.new_split", obj{"layout": leaf("other"), "ratio": 0, "direction": "horizontal", "side": "after"})
	if w.Layers[0].Root.Ratio != .5 {
		t.Fatal("zero ratio did not apply the default split")
	}
	run(t, m, s, "session.close_window", nil)
	for _, method := range []string{"session.new_layer", "session.new_split", "session.zoom_block"} {
		_, err := m.Call("me", method, obj{"session_id": s.ID})
		if e, ok := err.(*Error); !ok || e.Code != "conflict" {
			t.Fatalf("%s in empty session: %v", method, err)
		}
	}
}

func divided(direction string, ratio float64, before, after obj) obj {
	return obj{"split": obj{"direction": direction, "ratio": ratio, "before": before, "after": after}}
}

func TestFocusDirectionPrefersTouchingPanes(t *testing.T) {
	a, b, c, d := leaf("a"), leaf("b"), leaf("c"), leaf("d")
	rows := func(ratio float64, before, after obj) obj { return divided("vertical", ratio, before, after) }
	columns := func(ratio float64, before, after obj) obj { return divided("horizontal", ratio, before, after) }
	thin := columns(.5, columns(.9, a, rows(.5, b, c)), d)
	stack := rows(.5, rows(.2, a, b), c)
	for _, test := range []struct {
		name            string
		layout          obj
		from, direction string
		want            string
	}{
		{"thin column from the right", thin, "d", "left", "b"},
		{"thin column from the left", thin, "a", "right", "b"},
		{"nested stack down", stack, "b", "down", "c"},
		{"nested stack up", stack, "c", "up", "b"},
		{"closest corner without history", columns(.5, rows(.1, b, c), d), "d", "left", "b"},
		{"edge of the window", stack, "c", "down", "c"},
		{"nothing beside it", stack, "b", "left", "b"},
	} {
		m := &Model{}
		s := create(t, m, test.layout)
		w := s.Window("")
		ids := map[string]string{}
		for id, block := range s.Blocks {
			ids[block.Label] = id
		}
		run(t, m, s, "session.focus_block", obj{"block_id": ids[test.from]})
		run(t, m, s, "session.focus_direction", obj{"direction": test.direction})
		if got := s.Blocks[w.Focused].Label; got != test.want {
			t.Errorf("%s: %s from %s reached %s, expected %s", test.name, test.direction, test.from, got, test.want)
		}
	}
}

func TestFocusDirectionReturnsToTheCallersPane(t *testing.T) {
	m := &Model{}
	s := create(t, m, pair(divided("vertical", .3, leaf("top"), leaf("bottom")), leaf("side")))
	w := s.Window("")
	ids := w.blocks()
	for _, i := range []int{1, 0, 1} {
		run(t, m, s, "session.focus_block", obj{"block_id": ids[i]})
		run(t, m, s, "session.focus_direction", obj{"direction": "right"})
		if w.Focused != ids[2] {
			t.Fatal("right did not reach the side pane")
		}
		// Another user's visits leave this one's way back alone.
		for _, other := range []string{ids[1-i], ids[2]} {
			if _, err := m.Call("other", "session.focus_block", obj{"session_id": s.ID, "block_id": other}); err != nil {
				t.Fatal(err)
			}
		}
		run(t, m, s, "session.focus_direction", obj{"direction": "left"})
		if w.Focused != ids[i] {
			t.Fatalf("left returned to pane %d, expected %d", slices.Index(ids, w.Focused), i)
		}
	}
}
