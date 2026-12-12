package layout

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"
)

func leaf(name string) obj { return obj{"block": obj{"flavor": "test.shell", "label": name}} }

func pair(a, b obj) obj { return obj{"split": obj{"direction": "horizontal", "before": a, "after": b}} }

func run(t *testing.T, m *Model, s *Session, method string, a obj) obj {
	t.Helper()
	if a == nil {
		a = obj{}
	}
	if s != nil {
		a["session_id"] = s.ID
	}
	v, e := m.Call("me", method, a)
	if e != nil {
		t.Fatalf("%s: %v", method, e)
	}
	return v
}

func create(t *testing.T, m *Model, layout obj) *Session {
	r := run(t, m, nil, "session.create", obj{"label": "project", "initial_windows": []any{obj{"layout": layout}}})
	return m.Session(str(r, "session_id"))
}

func TestCreateAtomicAndIdempotent(t *testing.T) {
	closed, started := 0, 0
	m := &Model{MaxPanes: 2, Start: func(b *Block) error {
		if b.Label == "bad" {
			return errors.New("cannot start")
		}
		started++
		return nil
	}, Close: func(*Block) { closed++ }}
	bad := obj{"initial_windows": []any{obj{"layout": leaf("ok")}, obj{"layout": pair(leaf("ok"), leaf("bad"))}}}
	if _, e := m.Call("me", "session.create", bad); e == nil || len(m.Sessions) != 0 || closed != 2 || started != 2 {
		t.Fatal("partial commit", e, m.Sessions, closed)
	}
	a := obj{"idempotency_key": "retry", "initial_windows": []any{obj{"layout": pair(leaf("left"), leaf("right"))}}}
	x := run(t, m, nil, "session.create", a)
	y := run(t, m, nil, "session.create", a)
	if !reflect.DeepEqual(x, y) || len(m.Sessions) != 1 || started != 4 {
		t.Fatal("retried creation")
	}
	s := m.Sessions[0]
	_, e := m.Call("me", "session.new_split", obj{"session_id": s.ID, "layout": leaf("other"), "direction": "vertical", "side": "after"})
	if e == nil || started != 4 || s.Revision != 1 {
		t.Fatal("pane limit ignored")
	}
}

func TestSplitResizeFocusAndMove(t *testing.T) {
	m := &Model{}
	s := create(t, m, pair(leaf("a"), leaf("b")))
	w := s.Windows[0]
	root := w.Layers[0].Root
	a, b := root.Before.ID, root.After.ID
	res := run(t, m, s, "session.new_split", obj{"anchor_id": root.ID, "direction": "vertical", "side": "after", "layout": leaf("c"), "focus": true})
	c := res["block_ids"].([]string)[0]
	if w.Focused != c || root.ID != res["split_ids"].([]string)[0] {
		t.Fatal("wrong focus or split")
	}
	run(t, m, s, "session.resize_pane", obj{"direction": "vertical", "ratio": .3, "before_block_id": b, "after_block_id": c})
	v := object(root.view(Rect{0, 0, 1, 1})["split"])
	if object(v["after"])["rect"] != (Rect{0, .3, 1, .7}) {
		t.Fatal(v)
	}
	run(t, m, s, "session.focus_direction", obj{"direction": "up"})
	run(t, m, s, "session.focus_direction", obj{"direction": "right"})
	if w.Focused != b {
		t.Fatal(w.Focused)
	}
	r := run(t, m, nil, "focus_history.reverse", nil)
	if r["block_id"] != a || w.Focused != a {
		t.Fatal(r)
	}
	run(t, m, s, "session.swap_blocks", obj{"block_id": a, "other_block_id": b})
	run(t, m, s, "session.detach_block", obj{"block_id": c})
	if s.WindowID(c) != "" || s.Blocks[c] == nil {
		t.Fatal("detached block missing")
	}
	run(t, m, s, "session.move_block", obj{"block_id": c, "anchor_block_id": b})
	if !slices.Equal(w.blocks(), []string{b, c, a}) {
		t.Fatal(w.blocks())
	}
	run(t, m, s, "session.zoom_block", obj{"block_id": b})
	x := run(t, m, s, "session.float_block", obj{"block_id": c, "bounds": []any{.1, .1, .8, .8}})
	run(t, m, s, "session.focus_block", obj{"block_id": c})
	if w.Zoomed != "" || w.TiledZoomed != b {
		t.Fatal("zoom lost")
	}
	run(t, m, s, "session.set_layer_state", obj{"layer_id": x["layer_id"], "state": "minimized"})
	if w.Focused != b || w.Zoomed != b {
		t.Fatal("failed to focus tiled pane")
	}
	run(t, m, s, "session.close_layer", obj{"layer_id": x["layer_id"]})
	if len(w.Layers) != 1 || s.Blocks[c] != nil {
		t.Fatal("failed to close float")
	}
}

func TestTransferOwnershipAndUndo(t *testing.T) {
	released := 0
	m := &Model{Close: func(*Block) { released++ }}
	s := create(t, m, pair(leaf("a"), leaf("b")))
	dest := create(t, m, leaf("third"))
	w := s.Window("")
	before := w.blocks()
	run(t, m, s, "session.own_block", nil)
	if _, e := m.Call("other", "session.own_block", obj{"session_id": s.ID, "mode": "request"}); e != nil {
		t.Fatal(e)
	}
	m.Detach("me", s.ID)
	if s.Blocks[before[0]].Owner != "other" {
		t.Fatal("owner not handed over")
	}
	run(t, m, s, "session.transfer_window", obj{"window_id": w.ID, "to_session_id": dest.ID, "focus": true})
	if len(s.Blocks) != 0 || dest.Active != w.ID || dest.Blocks[before[0]].SessionID != dest.ID {
		t.Fatal("transfer failed")
	}
	run(t, m, dest, "block.close", obj{"block_id": before[0], "undoable": true})
	run(t, m, dest, "session.close_window", obj{"undoable": true})
	run(t, m, dest, "session.destroy", obj{"undoable": true})
	if _, e := m.Call("other", "client.undo_close", nil); e == nil {
		t.Fatal("different client undid close")
	}
	for range 3 {
		run(t, m, nil, "client.undo_close", nil)
	}
	if released != 0 || !slices.Equal(dest.Window("").blocks(), before) {
		t.Fatal("failed to restore layout")
	}
	run(t, m, dest, "session.close_window", obj{"undoable": true})
	m.closed[0].expires = time.Now().Add(-time.Second)
	m.Expire()
	if released != 2 {
		t.Fatal("expired blocks retained")
	}
}

func TestTargetsAndPersistence(t *testing.T) {
	m := &Model{}
	s := create(t, m, pair(leaf("same"), leaf("same")))
	w := s.Window("")
	bid := w.Focused
	run(t, m, s, "session.own_block", nil)
	run(t, m, s, "session.new_window", obj{"layout": leaf("unique")})
	r := run(t, m, nil, "target.resolve", obj{"kinds": []any{"window", "block"}, "queries": []any{"", "same", short(bid, 6), "2", "missing"}, "context": obj{"block_id": bid}})
	results := r["results"].([]obj)
	if object(results[0]["target"])["block_id"] != bid || results[1]["status"] != "ambiguous" || results[2]["status"] != "resolved" || object(results[3]["target"])["ordinal"] != 2 || results[4]["status"] != "not_found" {
		t.Fatal(r)
	}
	c := run(t, m, nil, "target.complete", obj{"kinds": []any{"block"}, "prefix": "SA", "scope": obj{"session": "Project", "window": "1"}})
	if len(c["completions"].([]obj)) != 2 {
		t.Fatal(c)
	}
	data, e := json.Marshal(m.Sessions)
	if e != nil {
		t.Fatal(e)
	}
	recovered := &Model{}
	if e := json.Unmarshal(data, &recovered.Sessions); e != nil {
		t.Fatal(e)
	}
	m.Disconnect("me")
	check := recovered.Session(s.ID)
	check.Revision = s.Revision
	if !reflect.DeepEqual(check.View(), s.View()) {
		t.Fatal("recovered view mismatch")
	}
}
