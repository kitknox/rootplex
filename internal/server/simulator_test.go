package server

import (
	"runtime"
	"testing"
	"time"

	"github.com/kitknox/rootplex/internal/setup"
	"github.com/kitknox/rootplex/internal/simulator"
	"github.com/kitknox/rootplex/internal/wire"
)

func TestSimulatorRuntimeAction(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	s, c, _ := scriptClient(t, "")
	check := func(enabled bool) {
		t.Helper()
		r, err := s.keymap(c, M{"server_actions": "configured"})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, a := range arr(r["actions"]) {
			if obj(a)["name"] == simulator.Action {
				found = true
			}
		}
		if found != enabled {
			t.Fatal(r)
		}
	}
	check(false)
	if runtime.GOOS != "darwin" {
		return
	}
	for _, enabled := range []bool{true, false} {
		if err := setup.SetSimulatorEnabled(enabled); err != nil {
			t.Fatal(err)
		}
		check(enabled)
	}
}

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
		r, err := s.simulatorPane(c, sid, w.ID, simulator.Device{Name: "iPhone Duo", Runtime: "27.0", UDID: id}, args)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	first := create("A", nil)
	if w.Focused != anchor || len(w.Layers) != 2 || w.Layers[1].ID != first["layer_id"] || w.Layers[1].Kind != "floating" {
		t.Fatal(first, w)
	}
	pane := session.Blocks[first["block_ids"].([]string)[0]]
	if pane.Label != "iPhone Duo · iOS 27.0" {
		t.Fatal(pane.Label)
	}
	pane.Label = "Checkout tests"
	layer := w.Layers[1]
	aspect := func() any {
		return session.View()["windows"].([]M)[0]["layers"].([]M)[1]["simulator_aspect"]
	}
	revision := session.Revision
	s.model.SetSimulatorAspect(sid, anchor, 2)
	s.model.SetSimulatorAspect(sid, pane.ID, 0)
	if aspect() != nil || session.Revision != revision {
		t.Fatal("unexpected hint")
	}
	s.model.SetSimulatorAspect(sid, pane.ID, 0.5)
	s.model.SetSimulatorAspect(sid, pane.ID, 2)
	if aspect() != 0.5 || session.Revision != revision+1 {
		t.Fatal("expected first display only", aspect())
	}
	layer.Minimized = true
	again := create("A", nil)
	if pane.Label != "Checkout tests" || !flag(again, "reused") || layer.Minimized || len(session.Blocks) != 2 || w.Focused != anchor {
		t.Fatal(again)
	}
	if aspect() != 0.5 {
		t.Fatal("reuse lost display")
	}
	if _, err := s.model.Call(c.id, "session.resize_layer", M{"session_id": sid, "layer_id": layer.ID, "bounds": []any{.1, .1, .6, .7}}); err != nil {
		t.Fatal(err)
	}
	s.model.SetSimulatorAspect(sid, pane.ID, 2)
	if aspect() != nil {
		t.Fatal("manual placement lost")
	}
	create("B", M{"direction": "horizontal", "side": "after", "ratio": .65, "anchor_id": anchor})
	if len(w.Layers) != 2 || len(session.Blocks) != 3 {
		t.Fatal(w)
	}
	inner := create("A", M{"display": "inner"})
	if flag(inner, "reused") || !flag(create("A", M{"display": "inner"}), "reused") {
		t.Fatal("pane reuse must match display")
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
