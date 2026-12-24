package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	lua "github.com/yuin/gopher-lua"

	"github.com/kitknox/rootplex/internal/terminal"
)

type script struct {
	control             func(string, M) (M, error)
	hosts, hostWarnings []M
	s                   *Server
	l                   *lua.LState
	layer               M
	actions             []any
	diagnostics         []M
	trust               []M
	programs            programConfig
	localRuleCount      int
	functions, keys     map[string]*lua.LFunction
	active              *client
	args                M
	queued              []M
	retiring            bool
	cancel              context.CancelFunc
	hooks               map[string][]*lua.LFunction
	pending             []luaEvent
	draining            bool
	waiting             string
	inbox               chan luaEvent
	stopped             bool
	stopCode            int
	depth               int
	dropped             bool
	api                 *lua.LTable
	timers              map[*time.Timer]bool
	stringBudget        int
}

func (x *script) close() {
	x.stopTimers()
	x.retiring = true
	x.pending = nil
	if x.active != nil {
		x.cancel()
		return
	}
	if !x.l.IsClosed() {
		x.l.Close()
	}
}

func (s *Server) reload() error {
	var b []byte
	var e error
	if s.cfg.ConfigFile != "" {
		b, e = os.ReadFile(s.cfg.ConfigFile)
		if e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
	}
	x, err := s.compile("init.lua", []any{M{"source": string(b)}})
	if err != nil {
		return err
	}
	hostsChanged := false
	var hostHash string
	if stored, err := s.readHosts(); err == nil {
		visible, warnings := stored.visible(x)
		x.diagnostics = append(x.diagnostics, warnings...)
		if s.lua != nil {
			old, _ := stored.visible(s.lua)
			hostHash = hostsHash(visible)
			hostsChanged = hostHash != hostsHash(old)
		}
	}
	if s.lua != nil {
		s.lua.close()
	}
	s.lua = x
	if hostsChanged {
		s.emit("", "hosts_changed", M{"hash": hostHash})
	}
	for _, b := range s.blocks {
		if b.term != nil && s.cfg.Restore {
			b.term.SetTrust(x.trust)
		}
	}
	generation, _ := s.config["generation"].(int)
	s.config = M{"generation": generation + 1, "hash": hash(b), "instance_id": s.instance, "path": s.cfg.ConfigFile, "exists": b != nil}
	return nil
}

func (s *Server) setScript(c *client, a M) (M, error) {
	v := arr(a["scripts"])
	result := M{"diagnostics": []M{}, "bindings": []any{}}
	var x *script
	if len(v) > 0 {
		var e error
		if x, e = s.compile("client", v); e != nil {
			return nil, bad(e.Error())
		}
		result["bindings"] = slices.DeleteFunc(slices.Sorted(maps.Keys(x.keys)), func(key string) bool { return strings.Contains(key, ">") })
		result["diagnostics"] = x.diagnostics
	}
	if c.script != nil {
		c.script.close()
	}
	c.script = x
	return result, nil
}

func (s *Server) validateAction(a M) error {
	if a["args"] != nil && obj(a["args"]) == nil {
		return bad("action arguments must be an object")
	}
	if a["origin"] == "script" {
		return bad("script is a reserved action origin")
	}
	names := map[string]bool{}
	for _, item := range arr(a["servers"]) {
		n := str(obj(item), "name")
		if n == "" || str(obj(item), "id") == "" || names[n] {
			return bad("each server needs a distinct name and a nonempty ID")
		}
		names[n] = true
	}
	block := strings.Contains(str(a, "action"), ".")
	if name := str(a, "server"); name != "" {
		if !names[name] || block {
			return bad("select a listed server for a Lua action")
		}
	} else if str(a, "session_id") == "" && (str(a, "block_id") != "" || block && s.isBlockMethod(str(a, "action"))) {
		return bad("block actions require session_id")
	}
	return nil
}

type luaEvent struct {
	name          string
	meta, payload M
	client        *client
	conn          *connectionState
	timer         *time.Timer
	interval      time.Duration
	fn            *lua.LFunction
}

// Called under s.mu. Keep user code out of the middle of a model update.
// Each VM drains its own queue in order after the update has committed.
func (s *Server) scriptEvent(sid, name string, p M) {
	if s.closing {
		return
	}
	deliver := func(x *script, c *client, event string, body M) {
		if x == nil || x.retiring || x.stopped || len(x.hooks[event]) == 0 && x.waiting != event {
			return
		}
		meta := M{"origin": "event", "event": event}
		for key, value := range map[string]string{
			"session_id": cmp.Or(sid, str(p, "session_id"), str(obj(p["session"]), "session_id")),
			"block_id":   str(p, "block_id"), "creator_name": str(p, "creator_name"),
			"client_id": cmp.Or(str(p, "client_id"), str(obj(p["client"]), "client_id")),
		} {
			if value != "" {
				meta[key] = value
			}
		}
		// Some payloads contain live client or layout maps. Snapshot these
		// before another operation gets a chance to change them.
		e := luaEvent{name: event, meta: meta, client: c}
		if c != nil {
			e.conn = c.conn
		}
		b, err := json.Marshal(body)
		if err != nil || len(b) > maxMessage || json.Unmarshal(b, &e.payload) != nil {
			return
		}
		if x.waiting == event {
			select {
			case x.inbox <- e:
			default:
			}
		}
		if len(x.hooks[event]) == 0 || x.args["event"] == event {
			return
		}
		if len(x.pending) >= 128 {
			if !x.dropped && c != nil && sid != "" {
				x.dropped = true
				for _, recipient := range s.clients {
					if recipient.conn != nil && (recipient.scope == "all" || recipient.attached[sid] != "") {
						recipient.conn.event("client_script_events_dropped", M{"client_id": c.id, "session_id": sid, "event_name": event})
					}
				}
			}
			return
		}
		x.pending = append(x.pending, e)
		x.schedule()
	}
	send := func(x *script, c *client) {
		deliver(x, c, name, p)
		if name == "block_event" && str(p, "name") != "" {
			deliver(x, c, str(p, "name"), obj(p["payload"]))
			deliver(x, c, str(p, "creator_name")+"."+str(p, "name"), obj(p["payload"]))
		}
	}
	send(s.lua, nil)
	for _, c := range s.clients {
		if c.script == nil || !c.wantsEvent(sid, name, p) {
			continue
		}
		send(c.script, c)
	}
}

func (x *script) schedule() {
	if x.draining || x.active != nil || x.retiring || x.stopped || len(x.pending) == 0 {
		return
	}
	x.draining = true
	go x.drain()
}

func (x *script) drain() {
	for {
		x.s.mu.Lock()
		if x.s.closing || x.retiring || x.stopped || x.active != nil || len(x.pending) == 0 {
			x.draining = false
			x.dropped = len(x.pending) > 0
			x.s.mu.Unlock()
			return
		}
		ev := x.pending[0]
		x.pending[0] = luaEvent{}
		x.pending = x.pending[1:]
		c := ev.client
		if c == nil {
			// Configuration hooks have no client identity. In particular
			// they never inherit local privileges from the event source.
			c = &client{scope: "all", peer: M{"kind": "script"}, info: M{}, attached: map[string]string{},
				conn: &connectionState{ctx: context.Background()}}
		}
		fns := x.hooks[ev.name]
		if ev.timer != nil {
			fns = nil
			if x.timers[ev.timer] {
				fns = []*lua.LFunction{ev.fn}
				if ev.interval == 0 {
					delete(x.timers, ev.timer)
				}
			}
		}
		for _, fn := range fns {
			if x.retiring || x.stopped || x.s.closing || ev.client != nil && c.conn != ev.conn {
				break
			}
			_, _, err := x.invoke(c, ev.meta, fn, ev.payload, 5*time.Second)
			if err != nil && !x.retiring {
				if ev.conn != nil {
					ev.conn.event("script_error", M{"event": ev.name, "message": err.Error()})
				} else {
					log.Printf("Lua handler for %s failed: %v", ev.name, err)
				}
			}
		}
		if ev.timer != nil && x.timers[ev.timer] {
			if c.conn != ev.conn {
				delete(x.timers, ev.timer)
			} else {
				ev.timer.Reset(ev.interval)
			}
		}
		x.s.mu.Unlock()
	}
}

func (x *script) stopTimers() {
	for t := range x.timers {
		t.Stop()
	}
	clear(x.timers)
}

// Timers share the ordered event queue. Rearm after callback completion so
// a slow handler never accumulates a backlog of repeating ticks.
func (x *script) timer(l *lua.LState, repeat bool) int {
	d, fn := luaDuration(l, 1), l.CheckFunction(2)
	if x.active == nil || x.active.script != x || x.control != nil || len(x.timers) >= 1024 {
		l.RaiseError("timers require an active client script with fewer than 1024 timers")
	}
	if repeat && d <= 0 {
		l.ArgError(1, "a repeating interval must be positive")
	}
	meta := M{"origin": "timer"}
	for _, k := range []string{"session_id", "block_id", "client_id"} {
		if v := x.args[k]; v != nil {
			meta[k] = v
		}
	}
	ev := luaEvent{name: "timer", meta: meta, fn: fn, client: x.active, conn: x.active.conn}
	if repeat {
		ev.interval = d
	}
	ev.timer = time.AfterFunc(d, func() {
		x.s.mu.Lock()
		defer x.s.mu.Unlock()
		if !x.timers[ev.timer] || x.s.closing || ev.client.conn != ev.conn {
			delete(x.timers, ev.timer)
			return
		}
		x.pending = append(x.pending, ev)
		x.schedule()
	})
	if x.timers == nil {
		x.timers = map[*time.Timer]bool{}
	}
	x.timers[ev.timer] = true
	l.Push(l.SetFuncs(l.NewTable(), map[string]lua.LGFunction{
		"active": func(l *lua.LState) int { l.Push(lua.LBool(x.timers[ev.timer])); return 1 },
		"cancel": func(l *lua.LState) int { delete(x.timers, ev.timer); ev.timer.Stop(); return 0 },
	}))
	return 1
}

func luaDuration(l *lua.LState, index int) time.Duration {
	seconds := float64(l.CheckNumber(index))
	if seconds < 0 || math.IsNaN(seconds) || seconds > 86400 {
		l.ArgError(index, "expected seconds from 0 to 86400")
	}
	return time.Duration(seconds * float64(time.Second))
}

func (x *script) wait(l *lua.LState) int {
	if x.control != nil {
		return luaResult(l, nil, errors.New("Event waits need server-side script support"))
	}
	if x.active == nil || x.waiting != "" {
		l.RaiseError("wait needs an active callback and cannot be nested")
	}
	event := l.CheckString(1)
	if event == "" {
		l.ArgError(1, "expected event name")
	}
	var fn *lua.LFunction
	var filter M
	timeout := 2
	switch p := l.Get(2).(type) {
	case *lua.LFunction:
		fn, timeout = p, 3
	case *lua.LTable:
		filter, timeout = luaObject(l, 2), 3
	case *lua.LNilType:
		timeout = 3
	}
	d := 24 * time.Hour
	if l.Get(timeout) != lua.LNil {
		d = luaDuration(l, timeout)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	x.waiting, x.inbox = event, make(chan luaEvent, 64)
	defer func() { x.waiting, x.inbox = "", nil }()
	ctx := l.Context()
	for {
		x.s.mu.Unlock()
		select {
		case e := <-x.inbox:
			x.s.mu.Lock()
			match := true
			for k, v := range filter {
				if !reflect.DeepEqual(e.payload[k], v) && !reflect.DeepEqual(e.meta[k], v) {
					match = false
					break
				}
			}
			if !match {
				continue
			}
			p, m := toLua(l, e.payload), toLua(l, e.meta)
			if fn != nil {
				l.CallByParam(lua.P{Fn: fn, NRet: 1}, p, m)
				ok := l.ToBool(-1)
				l.Pop(1)
				if !ok {
					continue
				}
			}
			l.Push(p)
			l.Push(m)
			return 2
		case <-timer.C:
			x.s.mu.Lock()
			l.Push(lua.LNil)
			l.Push(lua.LString("timeout"))
			return 2
		case <-ctx.Done():
			x.s.mu.Lock()
			l.RaiseError("%s", ctx.Err())
		}
	}
}

// Values crossing the script boundary are detached from model-owned maps.
func toLua(l *lua.LState, v any) lua.LValue {
	switch a := v.(type) {
	case nil:
		return lua.LNil
	case string:
		return lua.LString(a)
	case bool:
		return lua.LBool(a)
	case float64:
		return lua.LNumber(a)
	case M:
		t := l.NewTable()
		for k, x := range a {
			t.RawSetString(k, toLua(l, x))
		}
		return t
	case []any:
		t := l.NewTable()
		for _, x := range a {
			t.Append(toLua(l, x))
		}
		return t
	default:
		b, _ := json.Marshal(v)
		var o any
		json.Unmarshal(b, &o)
		return toLua(l, o)
	}
}

// JSON cannot express cycles or mixed array and object keys. Limit the
// expanded value as well as recursion depth. A small, acyclic Lua graph
// can encode exponentially many entries when its subtrees are reused.
func luaJSON(value lua.LValue) (any, error) {
	return decodeLua(value, false)
}

func decodeLua(value lua.LValue, setting bool) (any, error) {
	path := map[*lua.LTable]bool{}
	budget := maxMessage
	var decode func(lua.LValue) (any, error)
	decode = func(value lua.LValue) (any, error) {
		budget -= 8
		if budget < 0 {
			return nil, errors.New("Lua value exceeds the message budget")
		}
		switch v := value.(type) {
		case *lua.LNilType:
			return nil, nil
		case lua.LString:
			budget -= len(v)
			if budget < 0 {
				return nil, errors.New("Lua string exceeds the message budget")
			}
			return string(v), nil
		case lua.LNumber:
			n := float64(v)
			if math.IsNaN(n) || math.IsInf(n, 0) {
				return nil, errors.New("expected a finite number")
			}
			return n, nil
		case lua.LBool:
			return bool(v), nil
		case *lua.LTable:
			if path[v] {
				return nil, errors.New("cyclic Lua table")
			}
			if len(path) >= 32 {
				return nil, errors.New("Lua tables nested too deeply")
			}
			path[v] = true
			defer delete(path, v)
			n := v.Len()
			// A launch option declaration can mix a single positional
			// instruction with a named count, e.g. {"keep", values=1}.
			if setting && n == 1 && v.RawGetString("values") != lua.LNil {
				n = 0
			}
			if n > budget/8 {
				return nil, errors.New("Lua list exceeds the message budget")
			}
			var list []any
			var object M
			if n > 0 {
				list = make([]any, n)
			} else {
				object = M{}
			}
			var err error
			count := 0
			v.ForEach(func(k, item lua.LValue) {
				if err != nil {
					return
				}
				count++
				if n > 0 {
					i, ok := k.(lua.LNumber)
					if !ok || i < 1 || i > lua.LNumber(n) || i != lua.LNumber(int(i)) {
						err = errors.New("expected only contiguous numeric keys in a Lua list")
						return
					}
					list[int(i)-1], err = decode(item)
				} else {
					key, ok := k.(lua.LString)
					if setting && k == lua.LNumber(1) && v.RawGetString("values") != lua.LNil && v.RawGetString("1") == lua.LNil {
						key, ok = "1", true
					}
					if !ok {
						err = errors.New("Lua object keys must be strings")
						return
					}
					budget -= len(key)
					object[string(key)], err = decode(item)
				}
			})
			if err != nil {
				return nil, err
			}
			if n == 0 {
				return object, nil
			}
			if count != n {
				return nil, errors.New("Lua list has missing elements")
			}
			return list, nil
		default:
			return nil, fmt.Errorf("cannot encode a Lua %s as JSON", value.Type())
		}
	}
	return decode(value)
}

// Only call from inside a protected Lua invocation.
func luaObject(l *lua.LState, i int) M {
	if l.Get(i) == lua.LNil {
		return nil
	}
	v, err := luaJSON(l.CheckTable(i))
	if err != nil {
		l.ArgError(i, err.Error())
	}
	if obj(v) == nil {
		l.ArgError(i, "expected an object")
	}
	return obj(v)
}

func (s *Server) compile(name string, sources []any) (*script, error) {
	opts := lua.Options{SkipOpenLibs: true}
	if name == "client" {
		opts.RegistrySize, opts.RegistryMaxSize, opts.RegistryGrowStep = 1024, lua.RegistrySize, 256
	}
	l := lua.NewState(opts)
	x := &script{s: s, l: l, functions: map[string]*lua.LFunction{}, keys: map[string]*lua.LFunction{}, layer: M{"name": name}}
	x.hooks = map[string][]*lua.LFunction{}
	x.diagnostics = []M{}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	l.SetContext(ctx)
	for _, open := range []lua.LGFunction{lua.OpenBase, lua.OpenString, lua.OpenTable, lua.OpenMath} {
		l.Push(l.NewFunction(open))
		l.Push(lua.LString(""))
		l.Call(1, 0)
	}
	for _, fn := range []string{"dofile", "loadfile", "load", "loadstring", "require", "module", "print", "collectgarbage"} {
		l.SetGlobal(fn, lua.LNil)
	}
	if name == "client" {
		x.limitClientLibraries()
	}
	api := l.NewTable()
	x.api = api
	l.SetGlobal("rootplex", api)
	l.SetGlobal("rex", api)
	x.settings(api)
	if name == "init.lua" {
		x.programs.init()
	}
	l.SetFuncs(api, map[string]lua.LGFunction{
		"host": func(l *lua.LState) int {
			if name != "init.lua" || x.active != nil {
				l.RaiseError("host declarations belong in the local configuration")
			}
			value, err := luaJSON(l.Get(1))
			x.declareHost(obj(value), strings.TrimRight(l.Where(1), ": "), err)
			return 0
		},
		"invoke": x.nestedAction,
		"on": func(l *lua.LState) int {
			event, fn := l.CheckString(1), l.CheckFunction(2)
			if event == "" || len(x.hooks[event]) >= 64 {
				l.ArgError(1, "expected event name with fewer than 64 listeners")
			}
			x.hooks[event] = append(x.hooks[event], fn)
			return 0
		},
		"wait":  x.wait,
		"after": func(l *lua.LState) int { return x.timer(l, false) },
		"every": func(l *lua.LState) int { return x.timer(l, true) },
		"sleep": func(l *lua.LState) int {
			if x.active == nil {
				l.RaiseError("sleep needs an active callback")
			}
			d := luaDuration(l, 1)
			ctx := l.Context()
			s.mu.Unlock()
			select {
			case <-time.After(d):
			case <-ctx.Done():
			}
			s.mu.Lock()
			return 0
		},
		"stop": func(l *lua.LState) int {
			if x.active == nil || name != "client" {
				l.RaiseError("stop needs an active client script")
			}
			code := l.OptInt(1, 0)
			if code < 0 || code > 255 {
				l.ArgError(1, "exit status must be between 0 and 255")
			}
			x.stopped, x.stopCode = true, code
			x.cancel()
			l.RaiseError("script stopped")
			return 0
		},
		"servers": func(l *lua.LState) int {
			names := l.NewTable()
			for _, item := range arr(x.args["servers"]) {
				names.Append(lua.LString(str(obj(item), "name")))
			}
			l.Push(names)
			return 1
		},
		"mode": func(l *lua.LState) int {
			var declaration M
			if l.Get(1).Type() == lua.LTTable {
				declaration = luaObject(l, 1)
			} else {
				declaration = M{"name": l.CheckString(1)}
				maps.Copy(declaration, luaObject(l, 2))
			}
			if str(declaration, "name") == "" || !validMode(str(declaration, "name")) || x.active != nil {
				l.RaiseError("mode needs a name")
			}
			declaration["source"] = strings.TrimRight(l.Where(1), ": ")
			x.layer["modes"] = append(arr(x.layer["modes"]), declaration)
			return 0
		},
		"trust": func(l *lua.LState) int {
			if name != "init.lua" || x.active != nil {
				l.RaiseError("resume rules belong in the local configuration")
			}
			rule := luaObject(l, 1)
			if e := terminal.ValidateTrust(rule); e != nil {
				l.RaiseError("%s", e)
			}
			n := str(rule, "name")
			if !slices.ContainsFunc(x.trust, func(r M) bool { return r["name"] == n }) {
				x.programs.clear(n)
			}
			display := maps.Clone(rule)
			display["command"] = append([]any{rule["path"]}, arr(rule["args"])...)
			display["dir"] = rule["cwd"]
			x.programs.rules = append(x.programs.rules, M{"name": n, "source": strings.TrimRight(l.Where(1), ": "), "rule": display})
			x.addTrust(l, rule)
			return 0
		},
		"action": func(l *lua.LState) int {
			t := l.CheckTable(1)
			fields := l.NewTable()
			t.ForEach(func(k, v lua.LValue) {
				if k != lua.LString("run") {
					fields.RawSet(k, v)
				}
			})
			value, err := luaJSON(fields)
			if err != nil {
				l.ArgError(1, err.Error())
			}
			m := obj(value)
			n := str(m, "name")
			fn, ok := t.RawGetString("run").(*lua.LFunction)
			if n == "" || strings.Trim(n, "abcdefghijklmnopqrstuvwxyz0123456789_") != "" || !ok || x.active != nil {
				l.RaiseError("action needs a name and run function")
			}
			if x.functions[n] != nil {
				l.RaiseError("duplicate action %q", n)
			}
			if args := obj(m["args"]); args != nil && args["type"] != "object" {
				props := M{}
				required := []any{}
				for _, k := range slices.Sorted(maps.Keys(args)) {
					t, optional := strings.CutSuffix(str(args, k), "?")
					switch t {
					case "any":
						props[k] = M{}
					case "string", "integer", "number", "array", "object", "boolean":
						props[k] = M{"type": t}
					default:
						l.RaiseError("unknown argument type for %s", k)
					}
					if !optional {
						required = append(required, k)
					}
				}
				m["args"] = M{"type": "object", "properties": props, "required": required, "additionalProperties": false}
			}
			x.functions[n] = fn
			m["kind"] = "lua"
			m["source"] = strings.TrimRight(l.Where(1), ": ")
			m["category"] = cmp.Or(str(m, "category"), "Actions")
			m["title"] = cmp.Or(str(m, "title"), n)
			x.actions = append(x.actions, m)
			return 0
		},
		"bind":   func(l *lua.LState) int { return x.binding(l, false) },
		"unbind": func(l *lua.LState) int { return x.binding(l, true) },
		"server": func(l *lua.LState) int {
			name := l.CheckString(1)
			if x.serverID(name) == "" {
				l.RaiseError("unknown server %q", name)
			}
			target := l.NewTable()
			x.methods(target, name)
			l.Push(target)
			return 1
		},
	})
	x.methods(api, "")
	api.RawSetString("json", l.SetFuncs(l.NewTable(), map[string]lua.LGFunction{
		"encode": func(l *lua.LState) int {
			value, err := luaJSON(l.Get(1))
			if err != nil {
				return luaResult(l, nil, err)
			}
			var text []byte
			if flag(luaObject(l, 2), "indent") {
				text, err = json.MarshalIndent(value, "", "  ")
			} else {
				text, err = json.Marshal(value)
			}
			return luaResult(l, string(text), err)
		},
		"decode": func(l *lua.LState) int {
			var value any
			err := json.Unmarshal([]byte(l.CheckString(1)), &value)
			return luaResult(l, value, err)
		},
	}))
	layout := l.NewTable()
	api.RawSetString("layout", layout)
	layout.RawSetString("block", l.NewFunction(func(l *lua.LState) int {
		l.Push(toLua(l, M{"block": luaObject(l, 1)}))
		return 1
	}))
	for _, direction := range []string{"horizontal", "vertical"} {
		layout.RawSetString(direction, l.NewFunction(func(l *lua.LState) int {
			l.Push(toLua(l, M{"split": M{"direction": direction, "ratio": float64(l.CheckNumber(1)), "before": luaObject(l, 2), "after": luaObject(l, 3)}}))
			return 1
		}))
	}
	client := l.NewTable()
	api.RawSetString("client", client)
	client.RawSetString("queue", l.NewFunction(func(l *lua.LState) int {
		if x.active == nil || x.active.id == "" || x.args["action"] == nil {
			l.RaiseError("queue requires a client action")
		}
		item := M{"action": l.CheckString(1)}
		if args := luaObject(l, 2); args != nil {
			item["args"] = args
		}
		x.queued = append(x.queued, item)
		return 0
	}))
	for method, desc := range s.byName {
		if name, ok := strings.CutPrefix(method, "client."); ok {
			client.RawSetString(name, l.NewFunction(func(l *lua.LState) int {
				a := luaObject(l, 1)
				if a == nil {
					a = M{}
				}
				if obj(obj(desc["input_schema"])["properties"])["client_id"] != nil && a["client_id"] == nil {
					a["client_id"] = x.args["client_id"]
				}
				return x.call(l, "", method, a)
			}))
		}
	}
	ui := l.NewTable()
	api.RawSetString("ui", ui)
	for _, kind := range []string{"input", "choose", "confirm", "pick", "prompt"} {
		ui.RawSetString(kind, l.NewFunction(func(l *lua.LState) int {
			if x.active == nil || x.args["action"] == nil {
				return luaResult(l, nil, errors.New("failed"))
			}
			prompt := luaObject(l, 1)
			if str(prompt, "title") == "" {
				l.ArgError(1, "a prompt needs a title")
			}
			if kind != "prompt" {
				prompt["kind"] = kind
			}
			switch kind {
			case "confirm":
				prompt["items"] = []any{"Yes", "No"}
				prompt["kind"] = "pick"
			case "choose":
				prompt["kind"] = "pick"
			}
			if prompt["kind"] == "pick" {
				items := arr(prompt["items"])
				if len(items) == 0 || len(items) > 2000 || flag(prompt, "multiple") && flag(prompt, "allow_other") {
					l.ArgError(1, "invalid pick options")
				}
				seen := map[string]bool{}
				for i, v := range items {
					m := obj(v)
					if text, ok := v.(string); ok {
						m = M{"id": text}
					}
					id := str(m, "id")
					if id == "" || seen[id] {
						l.ArgError(1, "each item needs a distinct id")
					}
					seen[id] = true
					m["title"] = cmp.Or(str(m, "title"), id)
					items[i] = m
				}
			}
			until, _ := l.Context().Deadline()
			d := time.Until(until)
			if n, ok := prompt["timeout"].(float64); ok && n > 0 && n < d.Seconds() {
				d = time.Duration(n * float64(time.Second))
			}
			delete(prompt, "timeout")
			v, e := s.ask(x.active, "client_prompt_requested", M{"prompt": prompt, "action": x.args["action"], "timeout_ms": d.Milliseconds()}, d)
			if e != nil {
				reason := map[string]string{"timeout": "timeout", "not_supported": "unsupported", "client_unavailable": "no_client"}[str(wireError(e), "code")]
				if reason != "" {
					return luaResult(l, nil, errors.New(reason))
				}
				l.Push(lua.LNil)
				l.Push(lua.LString("failed"))
				l.Push(lua.LString(e.Error()))
				return 3
			}
			answer := obj(v)
			switch {
			case flag(answer, "cancelled"):
				return luaResult(l, nil, errors.New("cancelled"))
			case answer["text"] != nil && prompt["kind"] == "input":
				v = answer["text"]
			case answer["ids"] != nil:
				v = answer["ids"]
				if !flag(prompt, "multiple") {
					v = arr(v)[0]
				}
				if kind == "confirm" {
					v = v == "Yes"
				}
			}
			return luaResult(l, v, nil)
		}))
	}
	for _, v := range sources {
		src := obj(v)
		path := str(src, "name")
		if path == "" {
			path = name
		}
		fn, e := l.Load(strings.NewReader(str(src, "source")), path)
		if e == nil {
			e = l.CallByParam(lua.P{Fn: fn, Protect: true})
		}
		if e != nil {
			x.close()
			return nil, e
		}
	}
	if name == "init.lua" {
		x.localRuleCount = len(x.trust)
		x.finishPrograms()
	}
	return x, nil
}

func (x *script) binding(l *lua.LState, remove bool) int {
	source := strings.TrimRight(l.Where(1), ": ")
	key, ok := l.Get(1).(lua.LString)
	skip := func(reason string) int {
		x.diagnostics = append(x.diagnostics, M{"source": source, "severity": "error", "key": string(key), "message": reason})
		return 0
	}
	if !ok {
		return skip("expected a shortcut string")
	}
	m := M{"source": source}
	text := string(key)
	if mode, rest, ok := strings.Cut(text, "/"); ok && mode != "" && rest != "" {
		if !validMode(mode) {
			return skip("invalid mode name")
		}
		m["mode"] = mode
		text = rest
	}
	var keys []any
	parts := strings.Split(text, ">")
	for i, k := range parts {
		v, ok := shortcut(strings.TrimSpace(k))
		if !ok {
			return skip(fmt.Sprintf("invalid shortcut %q", k))
		}
		parts[i] = v
		keys = append(keys, v)
	}
	keyName := strings.Join(parts, ">")
	m["keys"] = keys
	fn, _ := l.Get(2).(*lua.LFunction)
	if fn != nil && m["mode"] != nil {
		return skip("function bindings cannot use a mode")
	}
	if remove {
		if l.Get(2) != lua.LNil && fn == nil {
			m["action"] = l.CheckString(2)
		}
		if fn != nil && x.keys[keyName] != fn {
			l.Push(lua.LNumber(0))
			return 1
		}
		if fn != nil {
			m["action"] = "client.key.forward"
		}
		if m["mode"] == nil && (m["action"] == nil || m["action"] == "client.key.forward") {
			delete(x.keys, keyName)
		}
		bindings := arr(x.layer["bindings"])
		kept := slices.DeleteFunc(bindings, func(v any) bool {
			b := obj(v)
			return b["mode"] == m["mode"] && reflect.DeepEqual(b["keys"], keys) && (m["action"] == nil || b["action"] == m["action"])
		})
		x.layer["bindings"] = kept
		x.layer["removals"] = append(arr(x.layer["removals"]), m)
		l.Push(lua.LNumber(len(bindings) - len(kept)))
		return 1
	}
	if fn != nil {
		if x.active != nil && x.keys[keyName] == nil {
			return skip("new shortcuts must be registered at load time")
		}
		x.keys[keyName] = fn
		if x.active != nil {
			return 0
		}
		m["action"] = "client.key.forward"
	} else {
		if x.active != nil {
			l.RaiseError("action shortcuts must be registered at load time")
		}
		if l.Get(2).Type() != lua.LTString || l.CheckString(2) == "" {
			return skip("expected a function or action name")
		}
		m["action"] = l.CheckString(2)
		if l.Get(3) != lua.LNil {
			m["args"] = luaObject(l, 3)
		}
	}
	x.layer["bindings"] = append(arr(x.layer["bindings"]), m)
	return 0
}

func (x *script) methods(api *lua.LTable, server string) {
	l := x.l
	session, block := l.NewTable(), l.NewTable()
	api.RawSetString("session", session)
	api.RawSetString("block", block)
	api.RawSetString("call", l.NewFunction(func(l *lua.LState) int {
		return x.call(l, cmp.Or(server, str(x.args, "server")), l.CheckString(1), luaObject(l, 2))
	}))
	for method, desc := range x.s.byName {
		if key, ok := strings.CutPrefix(method, "session."); ok {
			session.RawSetString(key, l.NewFunction(func(l *lua.LState) int {
				a := luaObject(l, 1)
				if a == nil {
					a = M{}
				}
				if server == "" && a["session_id"] == nil && x.args["session_id"] != nil && obj(obj(desc["input_schema"])["properties"])["session_id"] != nil {
					a["session_id"] = x.args["session_id"]
				}
				return x.call(l, cmp.Or(server, str(x.args, "server")), method, a)
			}))
		}
	}
	block.RawSetString("call", l.NewFunction(func(l *lua.LState) int {
		method, key, i := "block.method", l.CheckString(1), 2
		if l.Get(2).Type() == lua.LTString {
			method = key + "." + l.CheckString(2)
			i = 3
		}
		args := luaObject(l, i)
		a := M{}
		if method == "block.method" {
			a["method"] = key
		}
		if args != nil {
			a["args"] = args
		}
		for _, k := range []string{"session_id", "block_id"} {
			if args[k] != nil {
				a[k] = args[k]
				delete(args, k)
			} else if server == "" && x.args[k] != nil {
				a[k] = x.args[k]
			}
		}
		return x.call(l, cmp.Or(server, str(x.args, "server")), method, a)
	}))
}

func (x *script) serverID(name string) string {
	for _, v := range arr(x.args["servers"]) {
		if str(obj(v), "name") == name {
			return str(obj(v), "id")
		}
	}
	return ""
}

func (x *script) call(l *lua.LState, server, method string, a M) int {
	if x.active == nil || x.active.conn == nil {
		l.RaiseError("no active client")
	}
	if a == nil {
		a = M{}
	}
	var result any
	var err error
	if server != "" {
		if x.control != nil {
			return luaResult(l, nil, errors.New("A one-shot script can call only the connected server"))
		}
		id := x.serverID(server)
		if id == "" {
			l.RaiseError("unknown server")
		}
		result, err = x.s.ask(x.active, "client_call_requested", M{"server": id, "method": method, "args": a}, 10*time.Second)
	} else if x.active.id == "" && (method == "client.set_label" || method == "client.undo_close" || method == "session.attach" || method == "session.bootstrap" || method == "session.detach" || method == "data.connect") {
		err = bad("this operation requires an attached client")
	} else if method == "client.action" || method == "client.key" || method == "client.set_script" || method == "server.config_reload" {
		err = bad("recursive script operation")
	} else if x.control != nil {
		result, err = x.control(method, a)
	} else {
		result, err = x.s.call(x.active, method, a)
	}
	return luaResult(l, result, err)
}

func luaResult(l *lua.LState, result any, err error) int {
	if err != nil {
		l.Push(lua.LNil)
		l.Push(lua.LString(err.Error()))
		return 2
	}
	l.Push(toLua(l, result))
	return 1
}

func (x *script) invoke(c *client, a M, fn *lua.LFunction, p any, d time.Duration) (any, []M, error) {
	if x.active != nil || x.stopped || x.retiring {
		return nil, nil, conflict("script is busy or stopped")
	}
	conn := c.conn
	ctx, cancel := context.WithTimeout(conn.ctx, d)
	x.cancel = cancel
	x.active = c
	x.args = maps.Clone(a)
	if a["event"] == nil {
		x.args["client_id"] = c.id
	}
	x.queued = []M{}
	defer func() {
		cancel()
		x.cancel = nil
		x.active = nil
		x.args = nil
		x.queued = nil
		if x.retiring {
			x.close()
		} else {
			x.schedule()
		}
	}()
	l := x.l
	defer l.SetTop(l.GetTop())
	l.SetContext(ctx)
	x.stringBudget = luaStringBudget
	meta := maps.Clone(a)
	if meta["event"] == nil {
		meta["client_id"] = c.id
	}
	if api := x.api; api != nil {
		for _, k := range []string{"client_id", "session_id", "block_id", "args"} {
			api.RawSetString(k, toLua(l, meta[k]))
		}
	}
	e := l.CallByParam(lua.P{Fn: fn, NRet: 1, Protect: true}, toLua(l, meta), toLua(l, p))
	if x.retiring {
		return nil, nil, conflict("configuration changed during script execution")
	}
	if x.stopped {
		x.stopTimers()
		x.pending = nil
		conn.event("script_stopped", M{"code": x.stopCode})
		return nil, x.queued, nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, nil, failure("timeout", "script exceeded its execution time", 504)
	}
	if e != nil {
		return nil, nil, e
	}
	result, err := luaJSON(l.Get(-1))
	return result, x.queued, err
}

func (s *Server) runAction(c *client, a M) (M, error) {
	name := str(a, "action")
	script := s.lua
	if c.script != nil && c.script.functions[name] != nil {
		script = c.script
	}
	if script == nil || script.functions[name] == nil {
		return nil, missing("action")
	}
	if a["origin"] != "key" && a["origin"] != "palette" {
		a["origin"] = "api"
	}
	if a["args"] == nil {
		a["args"] = M{}
	}
	if err := script.validateArgs(name, obj(a["args"])); err != nil {
		return nil, err
	}
	result, q, e := script.invoke(c, a, script.functions[name], a["args"], 30*time.Second)
	r := M{"client_actions": q}
	if result != nil && result != true {
		r["result"] = result
	}
	return r, e
}

func (s *Server) handleKey(c *client, a M) (bool, error) {
	key := maps.Clone(obj(a["key"]))
	var prefix []string
	for i, v := range arr(a["prefix"]) {
		raw, _ := v.(string)
		n, ok := shortcut(raw)
		if !ok {
			return false, bad(fmt.Sprintf("invalid prefix[%d] %q", i, raw))
		}
		prefix = append(prefix, n)
	}
	if str(key, "action") == "release" {
		return false, nil
	}
	name := str(key, "key")
	for _, p := range []string{"key_", "digit_", "arrow_"} {
		name = strings.TrimPrefix(name, p)
	}
	if alias := map[string]string{"page_down": "pagedown", "page_up": "pageup", "wheel_up": "wheelup", "wheel_down": "wheeldown", "wheel_left": "wheelleft", "wheel_right": "wheelright", "bracket_left": "[", "bracket_right": "]", "comma": ",", "period": ".", "minus": "-", "slash": "/", "semicolon": ";", "quote": "'", "equal": "=", "backslash": "\\", "backquote": "\x60"}[name]; alias != "" {
		name = alias
	}
	for _, mod := range strings.Split(str(key, "mods"), "+") {
		if mod != "" && !strings.HasSuffix(mod, "_side") && !strings.HasSuffix(mod, "_lock") {
			name = mod + "+" + name
		}
	}
	name, ok := shortcut(name)
	if !ok {
		return false, nil
	}
	key["keybinding"] = name
	if len(prefix) > 0 {
		key["prefix"] = prefix
		name = strings.Join(prefix, ">") + ">" + name
	}
	a["origin"] = "key"
	for _, x := range []*script{c.script, s.lua} {
		if x == nil {
			continue
		}
		if fn := x.keys[name]; fn != nil {
			result, _, e := x.invoke(c, a, fn, key, 5*time.Second)
			if e != nil || result == true {
				return result == true, e
			}
		}
	}
	return false, nil
}

// RunClientScript uses the ordinary client-script environment for a one-shot
// action, forwarding API calls over the caller's existing client connection.
// No listeners, user configuration or local block processes are started.
func RunClientScript(id, source string, request M, control func(string, M) (M, error)) (M, error) {
	if id == "" || control == nil {
		return nil, bad("The script needs a control connection")
	}
	s := newServer(Config{})
	s.initCatalog()
	s.mu.Lock()
	defer s.mu.Unlock()
	conn := &connectionState{ctx: context.Background()}
	c := &client{id: id, conn: conn}
	x, err := s.compile("client", []any{M{"source": source, "name": "cli.lua"}})
	if err != nil {
		return nil, err
	}
	defer x.close()
	c.script = x
	x.control = control
	return s.runAction(c, request)
}

// CheckConfig loads a local configuration without starting any listeners or PTYs.
func CheckConfig(path string) (M, error) {
	s := newServer(Config{ConfigFile: path})
	s.initCatalog()
	if err := s.reload(); err != nil {
		return nil, err
	}
	defer s.lua.close()
	x := s.lua
	return M{
		"config": s.config, "diagnostics": x.diagnostics, "actions": x.actions,
		"bindings": x.layer["bindings"], "removals": x.layer["removals"], "modes": x.layer["modes"],
		"trust": x.trust[:x.localRuleCount], "settings": x.programs.settings, "removed_settings": x.programs.removed,
		"resume_rules": x.programs.rules, "resume_rules_omitted": x.programs.omitted,
	}, nil
}

func (x *script) validateArgs(name string, args M) error {
	for _, v := range x.actions {
		if str(obj(v), "name") == name {
			return validate(obj(obj(v)["args"]), args, name)
		}
	}
	return missing("action")
}

func (x *script) nestedAction(l *lua.LState) int {
	if x.active == nil || x.depth >= 16 {
		return luaResult(l, nil, bad("invoke requires a running action and at most 16 nested calls"))
	}
	name, args := l.CheckString(1), luaObject(l, 2)
	if args == nil {
		args = M{}
	}
	a := maps.Clone(x.args)
	a["origin"], a["action"], a["args"] = "script", name, args
	y := x
	if y.functions[name] == nil {
		y = x.s.lua
	}
	if y == nil || y.functions[name] == nil {
		return luaResult(l, nil, missing("action"))
	}
	if err := y.validateArgs(name, args); err != nil {
		return luaResult(l, nil, err)
	}
	if y != x {
		deadline, _ := l.Context().Deadline()
		v, q, err := y.invoke(x.active, a, y.functions[name], args, time.Until(deadline))
		if err == nil {
			x.queued = append(x.queued, q...)
		}
		return luaResult(l, v, err)
	}
	x.depth++
	prev, oldArgs, n := x.args, x.api.RawGetString("args"), len(x.queued)
	defer func() { x.depth--; x.args = prev; x.api.RawSetString("args", oldArgs) }()
	x.args = a
	x.api.RawSetString("args", toLua(l, args))
	if err := l.CallByParam(lua.P{Fn: x.functions[name], NRet: 1, Protect: true}, toLua(l, a), toLua(l, args)); err != nil {
		x.queued = x.queued[:n]
		return luaResult(l, nil, err)
	}
	return 1
}
