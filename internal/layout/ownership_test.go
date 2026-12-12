package layout

import "testing"

func TestHandoffAndResume(t *testing.T) {
	m := &Model{}
	s := create(t, m, pair(leaf("A"), leaf("B")))
	ids := s.Window("").blocks()
	a, b := s.Blocks[ids[0]], s.Blocks[ids[1]]
	own := func(client, mode string, ids ...string) {
		t.Helper()
		r, err := m.Call(client, "session.own_block", obj{"session_id": s.ID, "mode": mode, "block_ids": ids})
		if err != nil {
			t.Fatal(err)
		}
		if len(ids) == 2 && ids[0] == ids[1] && len(r["blocks"].([]obj)) != 1 {
			t.Fatal("duplicate claim", r)
		}
	}
	own("first", "request")
	own("second", "request")
	own("third", "take")
	own("fourth", "take")
	expect := func(first, second string) {
		t.Helper()
		if a.Owner != first || b.Owner != second {
			t.Fatalf("owners %q, %q, expected %q, %q", a.Owner, b.Owner, first, second)
		}
	}
	expect("fourth", "fourth")
	rev := s.Revision
	m.Lost("fourth")
	expect("third", "third")
	if s.Revision != rev+1 {
		t.Fatal("expected a single revision change")
	}
	own("first", "take", a.ID, a.ID)
	m.Resume("fourth")
	expect("first", "fourth")
	m.Disconnect("first")
	expect("fourth", "fourth")
	m.Detach("fourth", s.ID)
	m.Lost("third")
	expect("second", "second")
	m.Resume("third")
	expect("third", "third")
	if _, err := m.Call("second", "session.own_block", obj{"session_id": s.ID, "block_ids": []string{a.ID, "unknown"}}); err == nil {
		t.Fatal("unknown block accepted")
	}
	expect("third", "third")
}

func TestLatestRequestAndPermanentDisconnect(t *testing.T) {
	m := &Model{}
	s := create(t, m, leaf("A"))
	b := s.Blocks[s.Window("").Focused]
	for _, client := range []string{"first", "second", "third"} {
		_, e := m.Call(client, "session.own_block", obj{"session_id": s.ID, "mode": "request"})
		if e != nil {
			t.Fatal(e)
		}
	}
	if b.Owner != "first" {
		t.Fatal(b.Owner)
	}
	m.Lost("first")
	if b.Owner != "third" {
		t.Fatal(b.Owner)
	}
	m.Disconnect("first")
	m.Resume("first")
	if b.Owner != "third" {
		t.Fatal(b.Owner)
	}
	m.Disconnect("third")
	if b.Owner != "second" {
		t.Fatal(b.Owner)
	}
	m.Lost("second")
	if b.Owner != "" {
		t.Fatal(b.Owner)
	}
	m.Resume("second")
	if b.Owner != "second" {
		t.Fatal(b.Owner)
	}
}
