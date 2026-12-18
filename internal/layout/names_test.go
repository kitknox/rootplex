package layout

import (
	"regexp"
	"strings"
	"testing"
)

func TestSessionNames(t *testing.T) {
	valid := regexp.MustCompile(`^[a-z]+-[a-z]+$`)
	names := make(map[string]bool)
	for i := range sessionPairs {
		name := sessionPair(i)
		if !valid.MatchString(name) || names[name] {
			t.Fatalf("invalid or repeated pair %q", name)
		}
		names[name] = true
	}

	m := &Model{}
	for _, args := range []obj{nil, {"label": "  "}, {"label": " work "}} {
		r := run(t, m, nil, "session.create", args)
		s := m.Session(str(r, "session_id"))
		if !names[s.DefaultLabel] {
			t.Fatalf("unexpected or reused default %q", s.DefaultLabel)
		}
		delete(names, s.DefaultLabel)
		if strings.TrimSpace(str(args, "label")) == "work" {
			if s.Label != "work" {
				t.Fatalf("explicit label = %q", s.Label)
			}
			run(t, m, s, "session.set_label", obj{"label": ""})
		}
		if s.Label != s.DefaultLabel {
			t.Fatalf("got %q, want default %q", s.Label, s.DefaultLabel)
		}
	}
}

func TestSessionNameCollisions(t *testing.T) {
	m := &Model{}
	for i := range sessionPairs - 1 {
		m.Sessions = append(m.Sessions, &Session{Label: strings.ToUpper(sessionPair(i))})
	}
	last := sessionPair(sessionPairs - 1)
	if got := m.newSessionLabel(); got != last {
		t.Fatalf("got %q, want last unused pair %q", got, last)
	}

	// A renamed session still owns its default, even while awaiting undo.
	s := create(t, m, leaf("shell"))
	if s.DefaultLabel != last {
		t.Fatalf("default = %q, want %q", s.DefaultLabel, last)
	}
	for _, closeSession := range []bool{false, true} {
		if closeSession {
			run(t, m, s, "session.destroy", obj{"undoable": true})
		}
		if got := m.newSessionLabel(); !strings.HasSuffix(got, "-2") {
			t.Fatalf("expected numbered name after exhausting pairs, got %q", got)
		}
	}
}
