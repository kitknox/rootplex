//go:build tmux

package tmux

import (
	"slices"
	"strings"
	"testing"
)

func TestOtherSessionNotifications(t *testing.T) {
	var out strings.Builder
	g := &Gateway{}
	c := &controller{bridge: &bridge{gateway: g, state: &g.state}, out: &out}
	check := func(want ...string) {
		t.Helper()
		out.Reset()
		if err := c.notify(); err != nil {
			t.Fatal(err)
		}
		got := slices.Collect(strings.Lines(out.String()))
		for i := range got {
			got[i] = strings.TrimSuffix(got[i], "\n")
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("messages = %q, want %q", got, want)
		}
	}
	view, _ := modelView()
	work := buildSession(nil, view, &g.ids, 81, 21)
	other := buildSession(M{"session_id": "t", "label": "other"}, M{"windows": []M{
		{"window_id": "two", "label": "notes", "layers": []M{{"layout": M{"block_id": "d"}}}},
	}}, &g.ids, 81, 21)
	c.current, c.bridge.sessions = work, []*Session{work, other}
	check("%session-changed $0 workspace")
	check()

	work.Name = "session\nrenamed"
	other.Name = "more work"
	other.Active.Name = "journal"
	check("%session-renamed $0 session renamed", "%session-renamed $1 more work", "%unlinked-window-renamed @1 journal")
	check()

	extra := &Window{ID: 2, Name: "new", Active: &Pane{ID: 4}}
	other.Windows = append(other.Windows, extra)
	check("%unlinked-window-add @2")
	other.Active = extra
	extra.Active = &Pane{ID: 5}
	check("%session-window-changed $1 @2", "%window-pane-changed @2 %5")
	other.Windows = other.Windows[1:]
	check("%unlinked-window-close @1")

	c.current = other
	check("%session-changed $1 more work")
	check()
	c.current = work
	check("%session-changed $0 session renamed")
	c.bridge.sessions = []*Session{work}
	check("%unlinked-window-close @2", "%sessions-changed")
	check()
}
