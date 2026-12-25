package server

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func scriptClient(t *testing.T, source string) (*Server, *client, M) {
	t.Helper()
	s := newServer(Config{})
	s.initCatalog()
	if err := s.reload(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	c := &client{id: "example", scope: "all", attached: map[string]string{}, info: M{"kind": "app"}, conn: &connectionState{ctx: ctx, cancel: cancel, out: make(chan []byte, 512), pending: map[string]chan M{}}}
	s.clients[c.id] = c
	result, err := s.setScript(c, M{"scripts": []any{M{"source": source, "name": "test.lua"}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.closing = true
		s.lua.close()
		if c.script != nil {
			c.script.close()
		}
	})
	return s, c, result
}

func scriptNotification(t *testing.T, c *client, name string) M {
	t.Helper()
	timeout := time.After(2 * time.Second)
	for {
		select {
		case raw := <-c.conn.out:
			var msg M
			if err := json.Unmarshal(raw, &msg); err != nil {
				t.Fatal(err)
			}
			body := obj(msg["payload"])
			if body["type"] == name {
				return obj(body["payload"])
			}
			if body["type"] == "script_error" {
				t.Fatal(body)
			}
		case <-timeout:
			t.Fatalf("no %s received", name)
		}
	}
}

func TestLuaBindings(t *testing.T) {
	s, c, r := scriptClient(t, `rootplex.bind("control+g",function() return true end)
rootplex.bind("ctrl+hoem","invalid")
rootplex.bind("Ctrl+b>Alt+UP",function(ctx,ev)
  return ctx.origin=="key" and ev.keybinding=="alt+up" and ev.prefix[1]=="ctrl+b"
end)`)
	if !reflect.DeepEqual(r["bindings"], []string{"ctrl+g"}) || len(r["diagnostics"].([]M)) != 1 {
		t.Fatal(r)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old := c.script
	if _, err := s.setScript(c, M{"scripts": []any{M{"source": "error('bad')"}}}); err == nil || old != c.script {
		t.Fatal("failed load replaced original")
	}
	a := M{"key": M{"key": "arrow_up", "mods": "alt+alt_side+caps_lock"}, "prefix": []any{"control+b"}}
	if ok, err := s.handleKey(c, a); !ok || err != nil {
		t.Fatal(ok, err)
	}
	a["prefix"] = []any{"unknown"}
	if _, err := s.handleKey(c, a); err == nil {
		t.Fatal("invalid prefix accepted")
	}
	if len(c.conn.out) > 0 {
		t.Fatal("unexpected event")
	}
}

// A client sends one wheel step as a key, so wheel shortcuts share the
// parser, layers and Lua handlers with every other binding.
func TestLuaWheelBindings(t *testing.T) {
	s, c, r := scriptClient(t, `rootplex.bind("Control+WheelUp",function(ctx,ev) return ev.keybinding=="ctrl+wheelup" end)
rootplex.bind("cmd+shift+wheelleft","zoom")
rootplex.bind("ctrl+wheel","invalid")`)
	if !reflect.DeepEqual(r["bindings"], []string{"ctrl+wheelup"}) || len(r["diagnostics"].([]M)) != 1 {
		t.Fatal(r)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if keys := obj(arr(c.script.layer["bindings"])[1])["keys"]; !reflect.DeepEqual(keys, []any{"shift+cmd+wheelleft"}) {
		t.Fatal(keys)
	}
	for key, want := range map[string]bool{"wheel_up": true, "wheel_down": false} {
		ok, err := s.handleKey(c, M{"key": M{"key": key, "mods": "ctrl", "action": "press"}})
		if ok != want || err != nil {
			t.Fatal(key, ok, err)
		}
	}
}

func TestWheelShortcutAliases(t *testing.T) {
	for _, tc := range []struct{ physical, shortcut, wire string }{
		{"[WheelUp]", "wheelup", "wheel_up"},
		{"[WheelDown]", "wheeldown", "wheel_down"},
		{"[WheelLeft]", "wheelleft", "wheel_left"},
		{"[WheelRight]", "wheelright", "wheel_right"},
	} {
		t.Run(tc.physical, func(t *testing.T) {
			want := "ctrl+cmd+" + tc.shortcut
			s, c, r := scriptClient(t, `rootplex.bind("Command+Control+`+tc.physical+`", function(ctx, ev)
  return ev.keybinding == "`+want+`"
end)`)
			if !reflect.DeepEqual(r["bindings"], []string{want}) {
				t.Fatal(r)
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			key := M{"key": tc.wire, "mods": "super+ctrl", "action": "press"}
			if ok, err := s.handleKey(c, M{"key": key}); !ok || err != nil {
				t.Fatal(ok, err)
			}
			// A client can remove a physical binding using its short spelling.
			override := M{"name": "user", "removals": []any{M{"keys": []any{want}}}}
			result, err := s.keymap(c, M{"overrides": []any{override}})
			if err != nil || len(result["bindings"].([]M)) != 0 || len(result["diagnostics"].([]M)) != 0 {
				t.Fatal(result, err)
			}
		})
	}
}

func TestWheelShortcutSequence(t *testing.T) {
	s, c, _ := scriptClient(t, `rootplex.bind("ctrl+[WheelDown]>[WheelRight]", function(ctx, ev)
  return ev.prefix[1] == "ctrl+wheeldown" and ev.keybinding == "wheelright"
end)`)
	s.mu.Lock()
	defer s.mu.Unlock()
	key := M{"key": "wheel_right", "action": "press"}
	if ok, err := s.handleKey(c, M{"prefix": []any{"ctrl+wheeldown"}, "key": key}); !ok || err != nil {
		t.Fatal(ok, err)
	}
	// Keep unrelated physical names intact for clients that understand them.
	if got, ok := shortcut("Control+[KeyK]"); !ok || got != "ctrl+[KeyK]" {
		t.Fatal(got, ok)
	}
}

func TestLuaActions(t *testing.T) {
	s, c, _ := scriptClient(t, `rootplex.action{name="inner",args={name="string"},run=function(ctx,args)
 assert(ctx.origin=="script")
 rootplex.client.queue("test",{name=args.name})
 return args.name
end}
rootplex.action{name="outer",run=function(ctx,args)
 assert(ctx.origin=="api" and rootplex.client_id==ctx.client_id)
 local name=assert(rootplex.invoke("inner",{name="check"}))
 assert(rootplex.json.decode(rootplex.json.encode({name=name})).name==name)
 local a=rootplex.layout.block{flavor="demo"}
 local b=rootplex.layout.vertical(0.3,a,a)
 assert(b.split.after.block.flavor=="demo")
 return name
end}
rootplex.action{name="cycle",run=function() local a={} a[1]=a a[2]=a return a end}
rootplex.action{name="graph",run=function() local a={} for i=1,25 do a={a,a} end return a end}`)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range []M{{"action": "inner"}, {"action": "outer", "origin": "script"}, {"action": "outer", "server": "missing"}, {"action": "outer", "args": "bad"}, {"action": "cycle"}, {"action": "graph"}} {
		if _, e := s.call(c, "client.action", a); e == nil {
			t.Fatalf("expected failure: %v", a)
		}
	}
	r, err := s.call(c, "client.action", M{"action": "outer"})
	if err != nil || r["result"] != "check" || len(r["client_actions"].([]M)) != 1 {
		t.Fatal(r, err)
	}
}

func TestLuaListener(t *testing.T) {
	s, c, _ := scriptClient(t, `rootplex.action{name="listen",run=function()
 rootplex.on("sample.bell",function(ctx,ev)
   assert(ctx.origin=="event" and ctx.session_id=="s" and ctx.block_id=="b")
   rootplex.stop(ev.number)
 end)
end}`)
	s.mu.Lock()
	c.scope = "session"
	_, err := s.runAction(c, M{"action": "listen"})
	ev := M{"name": "bell", "creator_name": "sample", "block_id": "b", "payload": M{"number": float64(23)}}
	s.emit("other", "block_event", ev)
	c.attached["s"] = stamp()
	s.emit("s", "block_event", ev)
	obj(ev["payload"])["number"] = float64(99)
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if p := scriptNotification(t, c, "script_stopped"); num(p, "code") != 23 {
		t.Fatal(p)
	}
}

func TestLuaWaitAndReplace(t *testing.T) {
	s, c, _ := scriptClient(t, `rootplex.action{name="test",run=function()
 local _,why=rootplex.wait("none",0.001)
 assert(why=="timeout")
 rootplex.sleep(0.001)
 local ev,ctx=rootplex.wait("window_closed",function(ev) return ev.window_id=="chosen" end,2)
 return ctx.session_id
end}`)
	run := func(replace bool) {
		t.Helper()
		done := make(chan error, 1)
		go func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			v, err := s.runAction(c, M{"action": "test"})
			if err == nil && v["result"] != "session" {
				err = bad("incorrect wait result")
			}
			done <- err
		}()
		for deadline := time.Now().Add(time.Second); ; {
			s.mu.Lock()
			if c.script.waiting == "window_closed" {
				break
			}
			s.mu.Unlock()
			if time.Now().After(deadline) {
				t.Fatal("never reached wait")
			}
			time.Sleep(time.Millisecond)
		}
		if replace {
			s.setScript(c, M{"scripts": []any{}})
		} else {
			s.emit("wrong", "window_closed", M{"window_id": "bad"})
			s.emit("session", "window_closed", M{"window_id": "chosen"})
		}
		s.mu.Unlock()
		err := <-done
		if replace && (err == nil || !strings.Contains(err.Error(), "changed")) || !replace && err != nil {
			t.Fatal(err)
		}
	}
	run(false)
	run(true)
}

func TestLuaPrompt(t *testing.T) {
	s, c, _ := scriptClient(t, `rootplex.action{name="choose",run=function()
 return rootplex.ui.pick{title="Colors",items={"red",{id="blue"}}}
end}`)
	done := make(chan error, 1)
	go func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		v, err := s.runAction(c, M{"action": "choose"})
		if err == nil && v["result"] != "blue" {
			err = bad("incorrect pick result")
		}
		done <- err
	}()
	p := scriptNotification(t, c, "client_prompt_requested")
	if obj(arr(obj(p["prompt"])["items"])[1])["title"] != "blue" {
		t.Fatal(p)
	}
	s.mu.Lock()
	_, err := s.reply(c, M{"call_id": p["call_id"], "result": M{"ids": []any{"blue"}}})
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLuaTimers(t *testing.T) {
	s, c, _ := scriptClient(t, `rootplex.action{name="tick", run=function()
 local count=0
 local cancelled=rootplex.after(0,function() error("cancelled timer ran") end)
 assert(cancelled:active())
 cancelled:cancel()
 assert(not cancelled:active())
 local loop
 loop=rootplex.every(0.003,function(ctx)
   assert(ctx.origin=="timer")
   count=count+1
   if count==2 then
     loop:cancel()
     rootplex.after(0,function() rootplex.stop(count) end)
   end
 end)
end}`)
	s.mu.Lock()
	_, err := s.runAction(c, M{"action": "tick"})
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if m := scriptNotification(t, c, "script_stopped"); num(m, "code") != 2 {
		t.Fatal(m)
	}
}

func TestLuaRemoteCall(t *testing.T) {
	s, c, _ := scriptClient(t, `rootplex.action{name="remote",run=function(ctx,args)
 local target=rootplex.servers()[1]
 assert(target==ctx.server)
 local view=assert(rootplex.session.view{})
 return assert(rootplex.server(target).block.call("title",{session_id=ctx.session_id,block_id=view.focused})).title
end}`)
	done := make(chan error, 1)
	go func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		v, err := s.call(c, "client.action", M{"action": "remote", "server": "stage", "servers": []any{M{"name": "stage", "id": "remote-id"}}, "session_id": "session-id"})
		if err == nil && v["result"] != "OK" {
			err = bad("incorrect remote result")
		}
		done <- err
	}()
	for _, step := range []struct {
		method       string
		args, result M
	}{
		{"session.view", M{"session_id": "session-id"}, M{"focused": "block-id"}},
		{"block.method", M{"method": "title", "args": M{}, "session_id": "session-id", "block_id": "block-id"}, M{"title": "OK"}},
	} {
		p := scriptNotification(t, c, "client_call_requested")
		if p["method"] != step.method || p["server"] != "remote-id" || !reflect.DeepEqual(p["args"], step.args) {
			t.Fatal(p)
		}
		s.mu.Lock()
		_, err := s.reply(c, M{"call_id": p["call_id"], "result": step.result})
		s.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLuaLegacyUndo(t *testing.T) {
	s, c, _ := scriptClient(t, `rootplex.action{name="oldclose",run=function(ctx)
 assert(rootplex.call("session.destroy",{session_id=ctx.session_id,undoable=true}))
 end}`)
	s.mu.Lock()
	defer s.mu.Unlock()
	c.conn.revision = Revision
	created, err := s.call(c, "session.create", M{"initial_windows": []any{M{"layout": M{"block": M{"flavor": "com.superlogical.onboarding.onboarding"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	sid := str(created, "session_id")
	c.attached[sid] = "now"
	if _, err = s.call(c, "client.action", M{"action": "oldclose", "session_id": sid}); err != nil {
		t.Fatal(err)
	}
	if s.model.Session(sid) != nil {
		t.Fatal("script did not close session")
	}
	if _, err = s.call(c, "client.undo_close", M{}); err != nil || s.model.Session(sid) == nil {
		t.Fatal("script close not undoable", err)
	}
}
