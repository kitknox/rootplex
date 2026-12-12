package layout

import (
	"math/rand/v2"
	"testing"
)

// Exercise combinations of edits that individually have simple results but
// interact through layer placement, the active pane and held undo records.
func TestTopologyTransitions(t *testing.T) {
	rng := rand.New(rand.NewPCG(110, 788))
	m := &Model{MaxPanes: 12, MaxWindows: 5}
	s := create(t, m, pair(leaf("left"), leaf("right")))
	for step := 0; step < 1500; step++ {
		if len(s.Windows) == 0 {
			run(t, m, s, "session.new_window", obj{"layout": leaf("next")})
		}
		w := s.Windows[rng.IntN(len(s.Windows))]
		blocks := w.blocks()
		bid := blocks[rng.IntN(len(blocks))]
		_, l := s.find(bid)
		box := Rect{.2, .2, .6, .6}
		edit := func(name string, p obj) {
			p["session_id"] = s.ID
			// A generated request may legitimately fail (e.g. no more undo
			// records). A failure must leave a consistent layout too.
			_, _ = m.Call("me", name, p)
		}
		switch rng.IntN(16) {
		case 0:
			edit("session.new_window", obj{"layout": leaf("new")})
		case 1:
			edit("session.new_split", obj{"anchor_id": bid, "direction": "horizontal", "side": "after", "layout": leaf("next")})
		case 2:
			edit("session.new_layer", obj{"window_id": w.ID, "bounds": box, "layout": leaf("new")})
		case 3:
			edit("session.float_block", obj{"block_id": bid, "bounds": box})
		case 4:
			edit("session.set_layer_state", obj{"layer_id": l.ID, "state": "minimized"})
		case 5:
			edit("session.set_layer_state", obj{"layer_id": l.ID, "state": "normal", "focus": true})
		case 6:
			edit("session.focus_block", obj{"block_id": bid})
		case 7:
			edit("session.zoom_block", obj{"block_id": bid})
		case 8:
			edit("block.close", obj{"block_id": bid, "undoable": true})
		case 9:
			edit("session.close_window", obj{"window_id": w.ID, "undoable": true})
		case 10:
			edit("session.close_layer", obj{"layer_id": l.ID})
		case 11, 12:
			edit("client.undo_close", obj{})
		case 13:
			edit("session.detach_block", obj{"block_id": bid})
		case 14:
			ids := s.ids()
			edit("session.move_block", obj{"block_id": ids[rng.IntN(len(ids))], "anchor_block_id": bid})
		case 15:
			other := s.Windows[rng.IntN(len(s.Windows))].blocks()
			edit("session.swap_blocks", obj{"block_id": bid, "other_block_id": other[rng.IntN(len(other))]})
		}
		if len(s.Windows) > 0 && s.Window("") == nil {
			t.Fatalf("step %d: lost active window", step)
		}
		seen := map[string]bool{}
		for _, window := range s.Windows {
			if len(window.Layers) == 0 || window.Layers[0].Kind != "tiled" || len(window.blocks()) == 0 {
				t.Fatalf("step %d: empty window", step)
			}
			for _, layer := range window.Layers {
				if seen[layer.ID] {
					t.Fatalf("step %d: duplicate layer", step)
				}
				seen[layer.ID] = true
				if layer.Root != nil && layer.Root.find(layer.Focused) == nil {
					t.Fatalf("step %d: stale layer focus %s", step, layer.Focused)
				}
				for _, id := range layer.Root.blocks() {
					if seen[id] || s.Blocks[id] == nil {
						t.Fatalf("step %d: duplicate or missing block %s", step, id)
					}
					seen[id] = true
				}
			}
			if window.Focused != "" {
				owner, layer := s.find(window.Focused)
				if owner != window || layer.Minimized {
					t.Fatalf("step %d: stale window focus", step)
				}
			}
			if window.Zoomed != "" && window.Zoomed != window.Focused {
				t.Fatalf("step %d: stale zoom", step)
			}
			if window.TiledZoomed != "" && window.Layers[0].Root.find(window.TiledZoomed) == nil {
				t.Fatalf("step %d: stale tiled zoom", step)
			}
		}
	}
}
