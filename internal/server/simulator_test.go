package server

import (
	"testing"
	"time"

	"github.com/kitknox/rootplex/internal/simulator"
	"github.com/kitknox/rootplex/internal/wire"
)

func TestSimulatorPanePlacementAndReuse(t *testing.T) {
	s, c, _ := scriptClient(t, "")
	s.mu.Lock()
	defer s.mu.Unlock()
	s.model.Start = nil
	s.model.Owner = nil
	s.model.Emit = nil
	r, err := s.model.Call(c.id, "session.create", M{"initial_windows": []any{M{"layout": M{"block": M{"flavor": wire.Terminal + ".shell"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	sid := str(r, "session_id")
	session := s.model.Session(sid)
	w := session.Window("")
	anchor := w.Focused
	create := func(id string, args M) M {
		t.Helper()
		r, err := s.simulatorPane(c, sid, w.ID, simulator.Device{Name: "Duo", UDID: id}, args)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	first := create("A", nil)
	if w.Focused != anchor || len(w.Layers) != 2 || w.Layers[1].ID != first["layer_id"] || w.Layers[1].Kind != "floating" {
		t.Fatal(first, w)
	}
	layer := w.Layers[1]
	layer.Minimized = true
	again := create("A", nil)
	if !flag(again, "reused") || layer.Minimized || len(session.Blocks) != 2 || w.Focused != anchor {
		t.Fatal(again)
	}
	create("B", M{"direction": "horizontal", "side": "after", "ratio": .65, "anchor_id": anchor})
	if len(w.Layers) != 2 || len(session.Blocks) != 3 {
		t.Fatal(w)
	}
	create("C", M{"new_window": true})
	if len(session.Windows) != 2 || session.Active != w.ID {
		t.Fatal(session)
	}
}

func TestSimulatorPickerOnlyOnOrigin(t *testing.T) {
	s := newServer(Config{})
	origin, other := mockApp(t, s, "origin"), mockApp(t, s, "other")
	done := make(chan error, 1)
	go func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		_, err := s.prompt(origin, M{"prompt": M{"kind": "pick", "items": []any{M{"id": "phone"}}}}, time.Second, true)
		done <- err
	}()
	id := str(actionEvent(t, origin, "client_prompt_requested"), "call_id")
	if err := answer(s, origin, id, M{"ids": []any{"phone"}}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(other.conn.out) != 0 {
		t.Fatal("device picker reached another app")
	}
}
