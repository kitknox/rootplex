//go:build tmux

package tmux

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/kitknox/rootplex/internal/wire"
)

const modelLayout = "029f,81x21,0,0{40x21,0,0,0,40x21,41,0[40x5,41,0,1,40x15,41,6,2]}"

func modelView() (M, M) {
	top := M{"block_id": "b"}
	bottom := M{"block_id": "c"}
	stack := M{"split": M{"direction": "vertical", "ratio": 0.25, "before": top, "after": bottom}}
	tree := M{"split": M{"direction": "horizontal", "ratio": 0.5, "before": M{"block_id": "a"}, "after": stack}}
	w := M{"window_id": "one", "label": "project shell", "focused_block_id": "c",
		"layers": []M{{"layer_id": "main", "kind": "tiled", "layout": tree, "blocks": []any{
			M{"block_id": "a", "label": "git", "flavor": wire.Terminal + ".shell"},
			M{"block_id": "b", "label": "less"},
			M{"block_id": "c", "label": "editor"},
		}}}}
	return M{"session_id": "s", "label": "workspace", "active_window_id": "one", "windows": []any{w}}, w
}

func TestModelLayout(t *testing.T) {
	view, window := modelView()
	var ids idMap
	s := buildSession(nil, view, &ids, 81, 21)
	w := s.Active
	if w.Active.Key != "c" || w.Active.Window != w || w.Session != s || len(w.Panes) != 3 {
		t.Fatalf("unexpected active pane or links in %+v", w)
	}
	if got := layout(w); got != modelLayout || got != visibleLayout(w) {
		t.Fatalf("saved=%s visible=%s", got, visibleLayout(w))
	}
	window["zoomed_block_id"] = "c"
	w = buildSession(nil, view, &ids, 81, 21).Active
	if layout(w) != modelLayout || visibleLayout(w) != "a6df,81x21,0,0,2" || !w.Zoomed || w.Active.Width != 81 {
		t.Fatalf("saved=%s visible=%s zoom=%v active=%+v", layout(w), visibleLayout(w), w.Zoomed, w.Active)
	}
	delete(window, "zoomed_block_id")
	w = buildSession(nil, view, &ids, 1, 1).Active
	if w.Width != 3 || w.Height != 3 || !parseLayout(layout(w)).valid(0) {
		t.Fatalf("tiny client produced unusable rectangles: %s", layout(w))
	}
}

func TestModelStableIDs(t *testing.T) {
	view, window := modelView()
	var ids idMap
	first := buildSession(nil, view, &ids, 81, 21)
	window["label"] = "renamed"
	blocks := window["layers"].([]M)[0]["blocks"].([]any)
	blocks[0].(M)["flavor"] = "example.nonterminal"
	view["windows"] = []M{
		{"window_id": "other", "layers": []M{{"layout": M{"block_id": "d"}}}},
		window,
	}
	var group sync.WaitGroup
	for range 32 {
		group.Go(func() {
			s := buildSession(nil, view, &ids, 81, 21)
			w := s.Active
			if s.ID != first.ID || w.ID != first.Active.ID || w.Index != 1 || w.Name != "renamed" ||
				len(w.Panes) != 2 || w.Panes[0].ID != 1 || w.Panes[0].Index != 0 || w.Active.ID != first.Active.Active.ID ||
				s.Windows[0].ID == w.ID || s.Windows[0].Active.ID <= 2 {
				t.Errorf("unstable IDs or indexes: %+v", w)
			}
		})
	}
	group.Wait()
}

func TestModelFloatingZoom(t *testing.T) {
	view, window := modelView()
	window["layers"] = append(window["layers"].([]M),
		M{"layer_id": "first", "kind": "floating", "layout": M{"block_id": "d"}, "state": "minimized"},
		M{"layer_id": "second", "kind": "floating", "layout": M{"block_id": "e"}, "bounds": []any{.2, .1, .6, .8}})
	window["tiled_zoomed_block_id"], window["focused_block_id"] = "c", "e"
	w := buildSession(nil, view, &idMap{}, 100, 40).Active
	w.NewLayouts = true
	if w.Active.Key != "e" || w.Active.Fields["layer_id"] != "second" || w.ZoomPane.Key != "c" {
		t.Fatalf("incorrectly focused or zoomed: %+v", w)
	}
	if got := format("#{P:#{?@rootshell-minimized,#{pane_id} ,}}", w.Session, w, nil); got != "%3 " {
		t.Fatalf("minimized list = %q", got)
	}
	var v layoutV2
	if err := json.Unmarshal([]byte(visibleLayout(w)), &v); err != nil || v.Version != 2 || v.Layout == nil || len(v.Layout.Children) != 3 {
		t.Fatalf("bad visible JSON: %s (%v)", visibleLayout(w), err)
	}
	zoom, first, second := v.Layout.Children[0], v.Layout.Children[1], v.Layout.Children[2]
	if zoom.ID != "%2" || zoom.Active || zoom.Z != nil || zoom.Width != 100 ||
		!second.Active || first.Z == nil || *first.Z != 1 || second.Z == nil || *second.Z != 0 ||
		second.X != 21 || second.Y != 5 || second.Width != 58 || second.Height != 30 {
		t.Fatalf("invalid overlay coordinates or stacking: %s", visibleLayout(w))
	}
	w.setDimensions(200, 80)
	if w.Active.X != 41 || w.Active.Width != 118 || w.ZoomPane.Width != 200 || w.ZoomPane.cell.width != 99 {
		t.Fatalf("per-window resize lost saved placement: %s", layout(w))
	}
	if _, err := customLayout(w, layout(w)); err != nil {
		t.Errorf("own layout rejected: %v", err)
	}
	window["zoomed_block_id"] = "b"
	w = buildSession(nil, view, &idMap{}, 100, 40).Active
	w.NewLayouts = true
	if got := visibleLayout(w); got != `{"V":2,"L":{"t":"p","w":100,"h":40,"x":0,"y":0,"a":true,"i":1,"I":"%1"}}` {
		t.Errorf("full-window zoom should hide overlays: %s", got)
	}
}

func TestModelDivider(t *testing.T) {
	view, _ := modelView()
	w := buildSession(nil, view, &idMap{}, 81, 21).Active
	for _, tt := range []struct {
		vertical, absolute     bool
		amount                 int
		left, right, direction string
		ratio                  float64
	}{
		{false, false, 2, "a", "b", "horizontal", 42. / 80},
		{true, false, -2, "b", "c", "vertical", 3. / 20},
		{false, true, 18, "a", "b", "horizontal", 62. / 80},
		{true, true, 99, "b", "c", "vertical", 1. / 20},
	} {
		got, err := divider(w, w.Active, tt.vertical, tt.amount, tt.absolute)
		if err != nil || got["before_block_id"] != tt.left || got["after_block_id"] != tt.right || got["direction"] != tt.direction || got["ratio"] != tt.ratio {
			t.Errorf("%+v: %+v (%v)", tt, got, err)
		}
	}
	if got, err := divider(w, w.Panes[0], true, 1, false); got != nil || err != nil {
		t.Errorf("resize with no vertical split: %v, %v", got, err)
	}
}

func TestModelCustomLayout(t *testing.T) {
	view, window := modelView()
	w := buildSession(nil, view, &idMap{}, 81, 21).Active
	const changed = "26a5,81x21,0,0{20x21,0,0,0,60x21,21,0[60x7,21,0,1,60x13,21,8,2]}"
	plan, err := customLayout(w, changed)
	if err != nil || len(plan) != 2 || plan[0]["ratio"] != 7./20 || plan[1]["ratio"] != .25 {
		t.Fatalf("resize plan %+v (%v)", plan, err)
	}
	const flat = "ad08,92x20,0,0{30x20,0,0,0,30x20,31,0,1,30x20,62,0,2}"
	bad := strings.Replace(changed[5:], "21,8,2", "21,9,2", 1)
	for _, spec := range []string{"", changed[1:], changed + "tail", "0000," + changed[5:], flat,
		fmt.Sprintf("%04x,%s", layoutChecksum(bad), bad), `{"V":2,"L":null}`, `{"V":2,"L":{"w":1,"h":1,"t":"h","c":[null,null]}}`} {
		if plan, err = customLayout(w, spec); err == nil || plan != nil {
			t.Errorf("invalid layout accepted: %s", spec)
		}
	}
	tree := window["layers"].([]M)[0]["layout"].(M)["split"].(M)
	tree["after"].(M)["split"].(M)["direction"] = "horizontal"
	w = buildSession(nil, view, &idMap{}, 92, 20).Active
	plan, err = customLayout(w, flat)
	if err != nil || len(plan) != 2 || plan[0]["ratio"] != .5 || plan[1]["ratio"] != 30./91 {
		t.Fatalf("flat to nested: %+v (%v)", plan, err)
	}
	if other := equalize(w); len(other) != 2 || other[0]["ratio"] != plan[0]["ratio"] || other[1]["ratio"] != plan[1]["ratio"] {
		t.Errorf("uneven widths: %+v", other)
	}
}
