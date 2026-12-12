package server

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func mockApp(t *testing.T, s *Server, id string) *client {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	c := &client{id: id, info: M{"kind": "app", "label": id}, conn: &connectionState{ctx: ctx, cancel: cancel, out: make(chan []byte, 64), pending: map[string]chan M{}}}
	s.clients[id] = c
	return c
}

func actionEvent(t *testing.T, c *client, name string) M {
	t.Helper()
	select {
	case raw := <-c.conn.out:
		var m M
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		event := obj(m["payload"])
		if event["type"] != name {
			t.Fatalf("wanted %q, received %s", name, raw)
		}
		return obj(event["payload"])
	case <-time.After(time.Second):
		t.Fatalf("missing %s", name)
	}
	return nil
}

func answer(s *Server, c *client, id string, result any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.reply(c, M{"call_id": id, "result": result})
	return err
}

func TestActionQueue(t *testing.T) {
	s := newServer(Config{})
	app := mockApp(t, s, "app")
	caller := mockApp(t, s, "caller")
	caller.scope = "all"
	app.actions = []any{M{"name": "open"}}
	request := func(name string, limit int) <-chan error {
		result := make(chan error, 1)
		go func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			_, e := s.perform(caller, M{"client_id": app.id, "action": name, "timeout_ms": float64(limit)})
			result <- e
		}()
		return result
	}
	if e := <-request("missing", 100); e == nil || wireError(e)["status"] != 400 {
		t.Fatal(e)
	}
	if p := actionEvent(t, caller, "client_performed"); p["outcome"] != "refused" {
		t.Fatal(p)
	}
	first := request("open", 3000)
	event := actionEvent(t, app, "client_perform_requested")
	if obj(event["requester"])["client_id"] != caller.id {
		t.Fatal(event)
	}
	second := request("open", 3000)
	deadline := time.Now().Add(time.Second)
	for {
		s.mu.Lock()
		waiting := app.waiting
		s.mu.Unlock()
		if waiting == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("second action failed to queue")
		}
		time.Sleep(time.Millisecond)
	}
	if len(app.conn.out) != 0 {
		t.Fatal("sent second request before first was answered")
	}
	if e := answer(s, app, str(event, "call_id"), nil); e != nil {
		t.Fatal(e)
	}
	if e := <-first; e != nil {
		t.Fatal(e)
	}
	if p := actionEvent(t, caller, "client_performed"); p["outcome"] != "performed" {
		t.Fatal(p)
	}
	next := actionEvent(t, app, "client_perform_requested")
	if next["call_id"] == event["call_id"] {
		t.Fatal("duplicate request id")
	}
	app.conn.cancel()
	if e := <-second; e == nil || wireError(e)["status"] != 409 {
		t.Fatal(e)
	}
}

func TestPromptFanout(t *testing.T) {
	s := newServer(Config{})
	a, b := mockApp(t, s, "left"), mockApp(t, s, "right")
	done := make(chan error, 1)
	go func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		_, e := s.ask(a, "client_prompt_requested", M{"prompt": M{"kind": "pick", "items": []any{M{"id": "one"}}}}, 3*time.Second)
		done <- e
	}()
	left := str(actionEvent(t, a, "client_prompt_requested"), "call_id")
	right := str(actionEvent(t, b, "client_prompt_requested"), "call_id")
	if e := answer(s, a, left, M{"ids": []any{"wrong"}}); e == nil || wireError(e)["status"] != 400 {
		t.Fatal(e)
	}
	if e := answer(s, b, right, M{"ids": []any{"one"}}); e != nil {
		t.Fatal(e)
	}
	if p := actionEvent(t, a, "client_prompt_ended"); p["call_id"] != left {
		t.Fatal(p)
	}
	if e := answer(s, a, left, M{"cancelled": true}); e == nil || wireError(e)["status"] != 404 {
		t.Fatal(e)
	}
	if e := <-done; e != nil {
		t.Fatal(e)
	}
}

func TestKeymapLayers(t *testing.T) {
	s := newServer(Config{})
	app := mockApp(t, s, "app")
	s.lua = &script{layer: M{"name": "config", "modes": []any{M{"name": "edit", "exclusive": true}}, "bindings": []any{
		M{"keys": []any{"alt+x"}, "action": "local", "source": "config:3", "mode": "edit"},
	}}, actions: []any{M{"name": "local", "kind": "lua", "args": M{"type": "object", "required": []any{"id"}}}}}
	req := M{
		"server_actions": "none", "actions": []any{M{"name": "client.perform"}},
		"defaults": []any{M{"name": "base", "bindings": []any{M{"keys": []any{"cmd+D"}, "action": "A"}, M{"keys": []any{"ctrl+b"}, "action": "B"}}}},
		"overrides": []any{M{"name": "user", "bindings": []any{M{"keys": []any{"Ctrl+B", "x"}, "action": "unknown"}},
			"removals": []any{M{"keys": []any{"super+d"}}, M{"keys": []any{"escape"}, "mode": "edit"}}}},
	}
	r, e := s.keymap(app, req)
	if e != nil {
		t.Fatal(e)
	}
	bindings := r["bindings"].([]M)
	if len(bindings) != 3 || bindings[0]["action"] != "unknown" || bindings[1]["source"] != "config:3" {
		t.Fatal(bindings)
	}
	modes := r["modes"].([]M)
	if len(modes) != 1 || !flag(modes[0], "exclusive") || arr(arr(modes[0]["blocked"])[0])[0] != "esc" {
		t.Fatal(modes)
	}
	if len(r["diagnostics"].([]M)) != 3 {
		t.Fatal(r["diagnostics"])
	}
	req["overrides"] = []any{M{"name": "user", "removals": []any{M{"mode": "edit"}}}}
	r, e = s.keymap(app, req)
	if e != nil || r["modes"] != nil {
		t.Fatal(r, e)
	}
	req["overrides"] = []any{M{"name": "user", "removals": []any{M{"mode": "root"}}}}
	if _, e = s.keymap(app, req); e == nil {
		t.Fatal("reserved mode accepted")
	}
}
