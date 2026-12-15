package tui

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/kitknox/rootplex/internal/terminal"
)

func layoutFixture(t *testing.T) (M, M) {
	t.Helper()
	var view M
	err := json.Unmarshal([]byte(`{
    "label":"work","active_window_id":"main",
    "windows":[
      {"window_id":"main","label":"project","focused_block_id":"c","layers":[
         {"kind":"tiled","bounds":[0,0,1,1],
           "layout":{"split":{"direction":"horizontal","ratio":0.5,
             "before":{"block_id":"a"},
             "after":{"split":{"direction":"vertical","ratio":0.25,
                "before":{"block_id":"b"},"after":{"block_id":"c"}}}}},
           "blocks":[{"block_id":"a","label":"editor","flavor":"terminal"},{"block_id":"b"},{"block_id":"c"}]}
      ]},
      {"window_id":"test","label":"tests"}
    ]}`), &view)
	if err != nil {
		t.Fatal(err)
	}
	return view, view["windows"].([]any)[0].(M)
}

func TestLayoutDividerGeometry(t *testing.T) {
	view, _ := layoutFixture(t)
	s := Layout(view, 81, 22)
	if len(s.Panes) != 3 || s.Focused != "c" || s.Window != "main" || len(s.Dividers) != 2 {
		t.Fatal(s)
	}
	for i, want := range []Rect{{0, 0, 40, 21}, {41, 0, 40, 5}, {41, 6, 40, 15}} {
		p := s.Panes[i]
		if p.Rect != want || p.Focused != (i == 2) {
			t.Fatalf("pane %d geometry %+v want %+v", i, p, want)
		}
	}
	if s.Panes[0].Label != "editor" || s.Panes[0].Flavor != "terminal" {
		t.Fatal(s.Panes[0])
	}
	if d, ok := s.DividerAt(40, 11); !ok || d.Before != "a" || d.After != "b" || d.Ratio(32, 0) != .4 || d.Ratio(-100, 0) <= 0 || d.Ratio(1000, 0) >= 1 {
		t.Fatal(d)
	}
	if d, ok := s.DividerAt(73, 5); !ok || d.Before != "b" || d.After != "c" || d.Ratio(60, 15) != .75 {
		t.Fatal(d)
	}
	if _, ok := s.PaneAt(40, 19); ok {
		t.Fatal("divider hit a pane")
	}
	if p, ok := s.PaneAt(80, 20); !ok || p.ID != "c" {
		t.Fatal(p)
	}
	if _, ok := s.PaneAt(1, 21); ok {
		t.Fatal("status bar hit a pane")
	}
	if s.WindowAt(8, 21) != "main" || s.WindowAt(18, 21) != "test" || s.WindowAt(8, 0) != "" {
		t.Fatal(s.tabs)
	}
}

func TestScreenTinyAndZoom(t *testing.T) {
	view, win := layoutFixture(t)
	for w := range 25 {
		for h := range 12 {
			s := Layout(view, w, h)
			if w == 0 || h == 0 {
				if len(s.Panes) != 0 || s.Render(nil, "") != "" {
					t.Fatal("empty screen drew cells")
				}
				continue
			}
			for y := range max(1, h-1) {
				for x := range w {
					_, pane := s.PaneAt(x, y)
					_, edge := s.DividerAt(x, y)
					if pane == edge {
						t.Fatalf("gap or overlap %dx%d at %d,%d", w, h, x, y)
					}
				}
			}
			if p, ok := s.PaneAt(w-1, max(0, h-2)); !ok || !p.Focused {
				t.Fatalf("tiny screen lost focus %+v", s)
			}
		}
	}
	win["zoomed_block_id"] = "c"
	s := Layout(view, 81, 22)
	if len(s.Panes) != 1 || len(s.Dividers) != 0 || s.Panes[0].Rect != (Rect{0, 0, 81, 21}) || s.Panes[0].ID != "c" {
		t.Fatal(s)
	}
}

func TestScreenLayerStack(t *testing.T) {
	view, win := layoutFixture(t)
	layer := M{"kind": "floating", "bounds": []any{.25, .25, .5, .5}, "layout": M{"block_id": "pop"}}
	win["layers"] = append(win["layers"].([]any), layer)
	win["focused_block_id"] = "pop"
	s := Layout(view, 80, 21)
	if len(s.Panes) != 4 || s.Panes[3].Rect != (Rect{21, 6, 38, 8}) {
		t.Fatal(s.Panes)
	}
	if p, ok := s.PaneAt(40, 9); !ok || p.ID != "pop" {
		t.Fatal(p)
	}
	if _, ok := s.DividerAt(40, 9); ok {
		t.Fatal("overlay allowed background drag")
	}
	if _, ok := s.PaneAt(20, 5); ok {
		t.Fatal("overlay border leaked click")
	}
	if got := s.Render(nil, ""); !strings.Contains(got, "┌") || !strings.Contains(got, "┘") {
		t.Fatal(got)
	}
	win["tiled_zoomed_block_id"] = "a"
	if s := Layout(view, 80, 21); len(s.Panes) != 2 || len(s.Dividers) != 0 {
		t.Fatal(s)
	}
	layer["state"] = "minimized"
	if s := Layout(view, 80, 21); len(s.Panes) != 1 || s.Panes[0].ID != "a" {
		t.Fatal(s)
	}
}

func TestClipAndDiff(t *testing.T) {
	for _, tc := range []struct {
		s     string
		max   int
		want  string
		cells int
	}{
		{"e\u0301x", 1, "e\u0301", 1}, {"界a", 1, "", 0}, {"a界b", 3, "a界", 3},
		{"👩‍💻a", 2, "👩‍💻", 2}, {"🇩🇪a", 2, "🇩🇪", 2},
		{"\x1b[31mred\x1b[0m", 2, "\x1b[31mre", 2},
		{"a\x1b[2Jb\x1b]52;evil\a", 4, "ab", 2},
	} {
		got, n := clip(tc.s, tc.max, true)
		if got != tc.want || n != tc.cells || !utf8.ValidString(got) {
			t.Errorf("clip %q = %q %d", tc.s, got, n)
		}
	}
	view, win := layoutFixture(t)
	win["label"] = "\x1b]52;secret\a\napp"
	s := Layout(view, 21, 10)
	frames := map[string]terminal.Frame{
		"a": {Rows: []string{"\x1b[38;2;12;90;32m0123456789EXCESS"}},
		"c": {Rows: []string{"first", "second"}, CursorVisible: true, CursorX: 2, CursorY: 1},
	}
	var prior Display
	initial := s.RenderDiff(frames, "", &prior)
	if !strings.Contains(initial, "\x1b[38;2;12;90;32m0123456789") || strings.Contains(initial, "EXCESS") || strings.Contains(initial, "secret") || !strings.HasPrefix(initial, "\x1b[?2026h") || !strings.HasSuffix(initial, "\x1b[5;14H\x1b[?25h\x1b[?2026l") {
		t.Fatalf("initial %q", initial)
	}
	if diff := s.RenderDiff(frames, "", &prior); diff != "" {
		t.Fatalf("identical frame changed %q", diff)
	}
	f := frames["c"]
	f.Rows[1] = "updated"
	frames["c"] = f
	diff := s.RenderDiff(frames, "", &prior)
	if !strings.Contains(diff, "updated") || strings.Contains(diff, "first") || strings.Count(diff, "\x1b[2K") != 1 {
		t.Fatalf("unexpected row diff %q", diff)
	}
	f.CursorVisible = false
	frames["c"] = f
	if diff := s.RenderDiff(frames, "", &prior); diff != "\x1b[?25l" {
		t.Fatalf("cursor %q", diff)
	}
	if notice := s.RenderDiff(frames, "done\x1b[2J", &prior); !strings.Contains(notice, "done") || strings.Contains(notice, "\x1b[2J") {
		t.Fatal(notice)
	}
}
