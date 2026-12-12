//go:build tmux

package tmux

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func commandBridge() *bridge {
	var ids idMap
	layer := func(key string) M { return M{"kind": "tiled", "layout": M{"block_id": key}} }
	overlay := M{"kind": "floating", "layer_id": "overlay", "layout": M{"block_id": "extra"}, "bounds": []any{.1, .2, .5, .6}}
	work := buildSession(M{"session_id": "s1", "label": "work"}, M{"windows": []M{
		{"window_id": "w1", "label": "one", "layers": []M{layer("first"), overlay}},
		{"window_id": "w2", "label": "two", "layers": []M{layer("second")}},
	}}, &ids, 100, 50)
	other := buildSession(M{"session_id": "s2", "label": "workshop"}, M{"windows": []M{
		{"window_id": "w3", "label": "three", "layers": []M{layer("third")}},
	}}, &ids, 100, 50)
	return &bridge{sessions: []*Session{work, other}, current: work, control: true, width: 100, height: 50, state: &commandState{}}
}

func TestCommandTargets(t *testing.T) {
	b := commandBridge()
	for expr, want := range map[string]string{
		"work:two.0": "second", "$0:@0.%1": "extra", "work:0.+": "extra", "work:{end}": "second",
		"@2": "third", "%3": "third", "worksh:": "third", "=workshop:": "third", ".1": "extra", "": "first",
	} {
		got, err := b.resolve(expr, paneTarget)
		if err != nil || got.p == nil || got.p.Key != want {
			t.Errorf("resolve %q, want pane %q, got %+v (%v)", expr, want, got.p, err)
		}
	}
	for _, expr := range []string{"w:", "workshop:%0", "work:@2", "@2.%0", "work:@99.0", "$3:", "work:9.2", "%42", "=worksh:"} {
		if _, err := b.resolve(expr, paneTarget); err == nil {
			t.Errorf("accepted %q", expr)
		}
	}
}

func TestViewerQueries(t *testing.T) {
	b := commandBridge()
	tests := []struct {
		argv []string
		want string
	}{
		{[]string{"display-message", "-p", "#{version}"}, formatVersion + "\n"},
		{[]string{"ls", "-F", "#{session_id} #{session_name}"}, "$0 work\n$1 workshop\n"},
		{[]string{"lsw", "-t", "$1", "-F", "#{session_id} #{window_id} #{window_name}"}, "$1 @2 three\n"},
		{[]string{"lsp", "-sF", "#{pane_id} #{window_id}"}, "%0 @0\n%1 @0\n%2 @1\n"},
		{[]string{"list-panes", "-af", "#{pane_active}", "-F", "#{session_name}:#{window_index}.#{pane_index}"}, "work:0.0\nwork:1.0\nworkshop:0.0\n"},
		{[]string{"show", "-gqv", "history-limit"}, "2000\n"},
		{[]string{"show-window-options", "-g", "aggressive-resize"}, "aggressive-resize off\n"},
		{[]string{"show", "-gqv", "@absent"}, ""},
		{[]string{"set", "-wt", "@1", "@name", "x y"}, ""},
		{[]string{"showw", "-vt", "@1", "@name"}, "x y\n"},
		{[]string{"showw", "-qvt", "@0", "@name"}, ""},
	}
	for _, test := range tests {
		got, err := b.execute(test.argv)
		if err != nil || test.want != got {
			t.Errorf("execute %q = %q, %v; want %q", test.argv, got, err, test.want)
		}
	}
}

func TestControlClientSettings(t *testing.T) {
	b := commandBridge()
	_, err := b.execute([]string{"refresh", "-A", "%0:pause %1:continue", "-fpause-after=1,wait-exit,new-layouts", "-B", "sub:@*:#{window_layout}"})
	if err != nil || b.outputFlags[0] != "pause" || b.outputFlags[1] != "continue" || b.options["pause-after"] != "1" || b.options["wait-exit"] != "1" || b.subscriptions["sub"] != "@*:#{window_layout}" || !b.current.Active.NewLayouts {
		t.Fatalf("control setup failed: %v, %+v", err, b)
	}
	_, err = b.execute([]string{"refresh-client", "-B", "sub", "-f", "!new-layouts"})
	if err != nil || len(b.subscriptions) != 0 || b.current.Active.NewLayouts {
		t.Errorf("clearing settings: %v, %+v", err, b)
	}
	b.rememberSize("w1", 120, 40)
	b.applySettings(b.current)
	if w := b.current.Active; w.Width != 120 || w.Height != 40 || w.Panes[1].Width != 58 {
		t.Errorf("per-window resize: %+v", w)
	}
	for _, argv := range [][]string{{"refresh", "-A", "%1:bad"}, {"refresh", "-C", "0x50"}, {"refresh", "-C", "100000x100000"}, {"refresh", "-B", "bad:"}} {
		if _, err := b.execute(argv); err == nil {
			t.Errorf("accepted %q", argv)
		}
	}
}

func TestCommandBuffersAndPermissions(t *testing.T) {
	b := commandBridge()
	for _, argv := range [][]string{{"setb", "-b", "a", "hello"}, {"setb", "-ab", "a", " world"}} {
		if _, err := b.execute(argv); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.execute([]string{"pasteb", "-db", "a", "-t", "%99"}); err == nil {
		t.Fatal("pasted to unknown pane")
	}
	b.readOnly = true
	if _, err := b.execute([]string{"refresh", "-C", "140,50", "-C", "@0:200x60"}); err != nil || len(b.state.sizes) != 0 || b.width != 140 {
		t.Errorf("read-only client changed session dimensions: %v, %v", b.state.sizes, err)
	}
	if got, err := b.execute([]string{"showb"}); err != nil || got != "hello world\n" {
		t.Errorf("showb = %q, %v", got, err)
	}
	for _, argv := range [][]string{{"setb", "bad"}, {"killp"}, {"killw"}, {"send", "foo"}, {"capturep"}, {"detach", "-a"}, {"set", "-g", "mouse", "on"}} {
		if _, err := b.execute(argv); err == nil {
			t.Errorf("read-only accepted %q", argv)
		}
	}
	if _, err := b.execute([]string{"detach"}); err != nil || !b.detached {
		t.Errorf("detach failed: %v", err)
	}
}

func TestCaptureAndKeyboard(t *testing.T) {
	lines := strings.Split("h1 h2 h3 a b c", " ")
	for _, tt := range []struct{ start, end, want string }{{"", "", "a b c"}, {"-", "-1", "h1 h2 h3"}, {"-1", "0", "h3 a"}, {"0", "1", "a b"}, {"-100", "-", "h1 h2 h3 a b c"}} {
		first, stop, err := captureRange(len(lines), 3, tt.start, tt.end)
		got := lines[first:stop]
		if err != nil || strings.Join(got, " ") != tt.want {
			t.Errorf("capture %s..%s = %v, %v", tt.start, tt.end, got, err)
		}
	}
	if escapedCapture("\x1b[0m\\") != "\\033[0m\\134" {
		t.Errorf("capture escaping failed")
	}
	for key, want := range map[string]string{"Enter": "\r", "Space": " ", "C-b": "\x02", "M-C-c": "\x1b\x03", "0x2603": "☃", "^Z": "\x1a", "0x1b": "\x1b", "hello": "hello"} {
		if raw, event := inputKey(key); raw != want || event != nil {
			t.Errorf("key %q encoded as %q, %v", key, raw, event)
		}
	}
	if raw, event := inputKey("C-Up"); raw != "" || !reflect.DeepEqual(event, M{"key": "arrow_up", "mods": "ctrl"}) {
		t.Errorf("C-Up encoded as %q, %v", raw, event)
	}
}

func TestOverlayCommands(t *testing.T) {
	overlay := commandBridge().current.Active.Panes[1]
	for _, test := range []struct {
		args []string
		want []float64
	}{
		{[]string{"move-pane", "-t", "%1", "-R", "-5", "-D", "3"}, []float64{.05, .26, .5, .6}},
		{[]string{"move-pane", "-t", "%1", "-R", "500"}, []float64{.5, .2, .5, .6}},
		{[]string{"resize-pane", "-t", "%1", "-L", "-1"}, []float64{.11, .2, .49, .6}},
		{[]string{"resize-pane", "-t", "%1", "-D", "5"}, []float64{.1, .2, .5, .7}},
	} {
		c, err := parseCommand(test.args)
		if err != nil {
			t.Fatal(err)
		}
		got, err := layerBounds(c, overlay)
		if err != nil || !slices.Equal(got, test.want) {
			t.Errorf("bounds for %q = %v, %v", test.args, got, err)
		}
	}
}

func TestJoinWrapsAfterSlicingPhysicalRows(t *testing.T) {
	s := captureScreen{[]string{"old ", "row", "top ", "end", "", ""}, []bool{true, false, true, false, false, false}, 2}
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"capturep", "-pJ", "-S-2000", "-E-1"}, "old row\n"},
		{[]string{"capturep", "-pJ"}, "top end\n\n\n"},
		{[]string{"capturep", "-p"}, "top\nend\n\n\n"},
		{[]string{"capturep", "-pN", "-S-1", "-E0"}, "row\ntop \n"},
	} {
		c, err := parseCommand(tt.args)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.render(c)
		if err != nil || got != tt.want {
			t.Errorf("render(%q) = %q, %v; want %q", tt.args, got, err, tt.want)
		}
	}
}

func TestClientThemeReports(t *testing.T) {
	for _, tt := range []struct{ report, name, value string }{
		{"\x1b]10;rgb:ffff/8080/0000\x1b\\", "foreground", "#ff8000"},
		{"\x1b]11;rgb:f/0/a\a", "background", "#ff00aa"},
		{"\x1b]11;rgb:ff/70/11\a", "background", "#ff7011"},
	} {
		field, value, ok := reportedColor(tt.report)
		if !ok || field != tt.name || value != tt.value {
			t.Errorf("%q produced %q, %q", tt.report, field, value)
		}
	}
	for _, report := range []string{"", "\x1b]11;rgb:ff/00/ff", "\x1b]10;rgb:ff//00\a", "\x1b]52;rgb:ff/ff/ff\a"} {
		if _, _, ok := reportedColor(report); ok {
			t.Errorf("accepted %q", report)
		}
	}
}

func TestPrefixBindingsAreCommands(t *testing.T) {
	b := commandBridge()
	keys, err := b.execute([]string{"list-keys", "-T", "prefix"})
	if err != nil || !strings.Contains(keys, "bind-key -T prefix c new-window\n") {
		t.Fatalf("list-keys: %v, %q", err, keys)
	}
	for _, line := range strings.Split(strings.TrimSpace(keys), "\n") {
		parsed, err := parseCommands(line)
		if err != nil || len(parsed) != 1 || len(parsed[0]) < 5 {
			t.Fatalf("malformed binding %q: %v", line, err)
		}
		if _, err := parseCommand(parsed[0][4:]); err != nil {
			t.Errorf("binding %q: %v", line, err)
		}
	}
}

func TestSavedScreenBatchCache(t *testing.T) {
	b := commandBridge()
	b.captureCache = map[string]captureScreen{
		"first:true": {[]string{"old", "line1", "line2"}, []bool{false, false, false}, 1},
	}
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"capturep", "-paeq", "-S-2000", "-E-1"}, ""},
		{[]string{"capturep", "-paeq"}, "line1\nline2\n"},
	} {
		got, err := b.execute(tt.args)
		if err != nil || got != tt.want {
			t.Errorf("%q produced %q, %v", tt.args, got, err)
		}
	}
	if _, err := b.execute([]string{"set", "-g", "mouse", "on"}); err != nil || len(b.captureCache) != 0 {
		t.Errorf("stale capture cache: %v, %v", b.captureCache, err)
	}
}

func TestSplitMultibytePaste(t *testing.T) {
	b := commandBridge()
	p := b.current.Active.Panes[0]
	q := b.current.Active.Panes[1]
	for _, text := range []string{"π", "雪", "🌟"} {
		for i := 1; i < len(text); i++ {
			first := strings.Repeat("x", 1024-i)
			raw, err := b.keyBytes(p, first+text[:i])
			if err != nil || raw != first {
				t.Fatalf("first chunk %q/%d: %d %v", text, i, len(raw), err)
			}
			if raw, err = b.keyBytes(q, "ok"); raw != "ok" || err != nil {
				t.Fatalf("cross-pane carry %q %v", raw, err)
			}
			raw, err = b.keyBytes(p, text[i:]+"!")
			if err != nil || raw != text+"!" {
				t.Fatalf("last chunk %q/%d: %q %v", text, i, raw, err)
			}
		}
	}
	if _, err := b.keyBytes(p, "\x80"); err == nil {
		t.Fatal("invalid input accepted")
	}
}
