//go:build tmux

package tmux

import (
	"strings"
	"testing"
	"time"
)

func TestFormatClientRecords(t *testing.T) {
	view, _ := modelView()
	s := buildSession(nil, view, &idMap{}, 81, 21)
	w, p := s.Active, s.Active.Active
	p.Fields["cursor_x"] = "7"
	p.Fields["mouse_button_flag"] = "1"
	p.Fields["mouse_sgr_flag"] = "1"
	p.Fields["pane_private_modes"] = "7,25,1002,1006"
	p.Fields["pane_current_path"] = "/tmp/a folder"
	s.Fields["session_attached"] = "2"
	const columns = "#{session_id} #{window_id} #{window_active} #{window_index} #{window_zoomed_flag} #{pane_id} #{window_width} #{window_height} #{window_layout} #{window_visible_layout} #{window_name}"
	const state = "#{pane_id};#{cursor_x};#{cursor_y};#{cursor_flag};#{cursor_shape};#{cursor_blinking};#{alternate_on};#{alternate_saved_x};#{alternate_saved_y};#{insert_flag};#{wrap_flag};#{keypad_flag};#{keypad_cursor_flag};#{origin_flag};#{mouse_all_flag};#{mouse_any_flag};#{mouse_button_flag};#{mouse_standard_flag};#{mouse_utf8_flag};#{mouse_sgr_flag};#{pane_private_modes};#{bracketed_paste};#{scroll_region_upper};#{scroll_region_lower};#{pane_tabs}"
	const windows = "#{session_name}\t#{window_id}\t#{window_name}\t#{window_width}\t#{window_height}\t#{window_layout}\t#{window_flags}\t#{?window_active,1,0}\t#{window_visible_layout}\t#{pane-border-status}"
	for template, want := range map[string]string{
		columns: "$0 @0 1 0 0 %2 81 21 " + modelLayout + " " + modelLayout + " project shell",
		state:   "%2;7;0;1;default;0;0;4294967295;4294967295;0;1;0;0;0;0;1;1;0;0;1;7,25,1002,1006;0;0;14;8,16,24,32",
		windows: "workspace\t@0\tproject shell\t81\t21\t" + modelLayout + "\t*\t1\t" + modelLayout + "\toff",
		"#{window_layout}|#{window_zoomed_flag}|#{pane_id}|#{pane-border-status}|#{pane-scrollbars}|#{version}|#{window_panes}|#{pane-border-type}": modelLayout + "|0|%2|off|off|" + formatVersion + "|3|single",
		"#{q:session_id}\t#{q:window_id}\t#{q:pane_id}\t#{q:pane_current_path}":                                                                     "\\$0\t@0\t\\%2\t/tmp/a\\ folder",
		"#{session_id} #{session_windows} #{session_attached} #{session_name}":                                                                      "$0 1 2 workspace",
		"#{window_id} #{window_index} #{window_panes} #{window_active} #{window_linked} #{window_name}":                                             "@0 0 3 1 0 project shell",
		"#{pane_active} #{pane_width}x#{pane_height} #{pane_left},#{pane_top} #{pane_right},#{pane_bottom}":                                         "1 40x15 41,6 80,20",
		"#{pane_at_left},#{pane_at_right},#{pane_at_top},#{pane_at_bottom}":                                                                         "0,1,0,1",
		"#S:#I.#P #D #W #F #T": "workspace:0.2 %2 project shell * editor",
	} {
		if got := format(template, s, w, p); got != want {
			t.Errorf("%q returned %q, want %q", template, got, want)
		}
	}
}

func TestFormatTitleSubscription(t *testing.T) {
	view, _ := modelView()
	s := buildSession(nil, view, &idMap{}, 81, 21)
	w := s.Active
	s.Fields["host_short"] = "node"
	const template = "#{?automatic-rename,#{?#{||:#{==:#{pane_title},#{host_short}},#{m:#{host_short}.*,#{pane_title}}},#{window_name},#{pane_title}},#{window_name}}"
	for _, tt := range []struct{ rename, title, want string }{
		{"off", "working", "project shell"},
		{"on", "node", "project shell"},
		{"on", "node.local", "project shell"},
		{"on", "editing files", "editing files"},
		{"on", "#{window_name}", "#{window_name}"},
	} {
		w.Fields["automatic-rename"] = tt.rename
		w.Active.Fields["pane_title"] = tt.title
		if got := format(template, s, nil, nil); got != tt.want {
			t.Errorf("%+v: got %q", tt, got)
		}
	}
}

func TestFormatModifiers(t *testing.T) {
	view, _ := modelView()
	s := buildSession(nil, view, &idMap{}, 81, 21)
	w := s.Active
	s.Fields["@value"] = "session"
	w.Fields["@value"] = "window"
	w.Active.Fields["@value"] = "pane"
	w.Fields["@list"] = "#{P:#{@value} }"
	w.Panes[1].Fields["@mark"] = "1"
	w.Fields["@utf8"] = "αβγ"
	w.Fields["@path"] = "/tmp/project"
	w.Fields["@title"] = "a#b'c\td\ne"
	s.Fields["session_created"] = "1609459200"
	for template, want := range map[string]string{
		"#{P:#{?@mark,#{pane_id} ,}}": "%1 ",
		"#{P:#D ,[#{pane_id}]}":       "%0 %1 [%2]",
		"#{W:#I,*#I}":                 "*0",
		"#{E:@list}":                  "window window pane ",
		"#{?#{&&:#{!=:#P,0},#{m/i:ED*,#T}},a#,b#},bad}":             "a,b}",
		"#{?@missing,bad,window_active,yes,no}":                     "yes",
		"#{?@missing,bad,#{?pane_active,##,no}}":                    "#",
		"#{m/r:^pro.*ell$,#{window_name}}":                          "1",
		"#{b:@path}|#{d:@path}|#{m:*/project,#{@path}}":             "project|/tmp|1",
		"#{=2:@utf8} #{=-2:@utf8} #{n:@utf8}":                       "αβ βγ 3",
		"#{q:@title}":                                               "a\\#b\\'c\\\td\\\ne",
		"#{@title}":                                                 "a#b'c\td e",
		"#{t:session_created}":                                      time.Unix(1609459200, 0).Format(time.ANSIC),
		"#{t/f/%Y-%m-%d/:session_created}":                          time.Unix(1609459200, 0).Format("2006-01-02"),
		"#{T:status-left}":                                          "[workspace] ",
		"#{set-clipboard}/#{set-titles}/#{mouse}/#{remain-on-exit}": "external/0/0/off",
		"literal ## #, #} #: #{l:#{pane_id}} #{missing}":            "literal # , } : #{pane_id} ",
	} {
		if got := format(template, s, w, nil); got != want {
			t.Errorf("%q returned %q, want %q", template, got, want)
		}
	}
}

func TestFormatBounds(t *testing.T) {
	if got := format("#{version} #{pane_id}", nil, nil, nil); got != formatVersion+" " {
		t.Errorf("no target: %q", got)
	}
	view, _ := modelView()
	s := buildSession(nil, view, &idMap{}, 81, 21)
	s.Fields["@recursive"] = "#{E:@recursive}"
	s.Fields["@amplify"] = "#{P:#{E:@amplify}}"
	for _, template := range []string{"#{E:@recursive}", "#{E:@amplify}", "#{not_closed", "#(echo unsupported)", "#{=bogus:pane_id}", strings.Repeat("x", (4<<20)+1)} {
		if got := format(template, s, nil, nil); got != "" {
			t.Errorf("malformed or excessive format returned %d characters", len(got))
		}
	}
}
