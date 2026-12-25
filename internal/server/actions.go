package server

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type actionQueue struct {
	performing chan struct{}
	waiting    int
	prompts    map[string]*promptRound
}

func unavailable(message string) error { return failure("client_unavailable", message, 409) }

func (s *Server) reply(c *client, a M) (M, error) {
	id := str(a, "call_id")
	if c.conn == nil {
		return nil, missing("call")
	}
	ch := c.conn.pending[id]
	if ch == nil {
		return nil, missing("call")
	}
	_, ok := a["result"]
	if ok == (a["error"] != nil) {
		return nil, bad("Supply exactly one result or error")
	}
	if err := obj(a["error"]); err != nil {
		msg := str(err, "message")
		if len(msg) > 4096 {
			msg = msg[:4093]
			for !utf8.ValidString(msg) {
				msg = msg[:len(msg)-1]
			}
			err["message"] = msg + "…"
		}
	}
	if round := c.prompts[id]; round != nil {
		if a["error"] == nil {
			if err := validatePrompt(round.prompt, obj(a["result"])); err != nil {
				return nil, err
			}
		}
		round.leave(id)
		if a["error"] != nil && len(round.members) > 0 {
			return M{}, nil
		}
		round.finish("answered")
	} else {
		delete(c.conn.pending, id)
	}
	ch <- a
	return M{}, nil
}

func replyValue(reply M) (any, error) {
	if r := obj(reply["error"]); r != nil {
		code := str(r, "code")
		status := map[string]int{"not_supported": 400, "refused": 403, "internal": 500}[code]
		if status == 0 {
			code, status = "internal", 500
		}
		return nil, failure(code, str(r, "message"), status)
	}
	return reply["result"], nil
}

// The connection's reader handles replies independently while the original
// command waits. No network-dependent wait may hold the server's model lock.
func (s *Server) ask(target *client, event string, p M, timeout time.Duration) (any, error) {
	conn := target.conn
	if conn == nil {
		return nil, unavailable("The requested client has disconnected")
	}
	if event == "client_prompt_requested" {
		return s.prompt(target, p, timeout, false)
	}
	id := "call:" + uuid()
	p["call_id"] = id
	wait := make(chan M, 1)
	conn.pending[id] = wait
	conn.event(event, p)
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(conn.pending, id) }()
	select {
	case reply := <-wait:
		return replyValue(reply)
	case <-conn.ctx.Done():
		return nil, unavailable("The connection closed before the action completed")
	case <-time.After(timeout):
		return nil, failure("timeout", "The action exceeded its response deadline", 504)
	}
}

// All recipients share one reply channel. As soon as an answer is accepted,
// remove the corresponding IDs under the same lock, so only one answer wins.
type promptRound struct {
	prompt  M
	members map[string]promptMember
}
type promptMember struct {
	client *client
	conn   *connectionState
	stop   func() bool
}

func (r *promptRound) leave(id string) {
	m, ok := r.members[id]
	if !ok {
		return
	}
	m.stop()
	delete(m.conn.pending, id)
	delete(m.client.prompts, id)
	delete(r.members, id)
}

func (r *promptRound) finish(reason string) {
	for id, m := range r.members {
		r.leave(id)
		if m.conn.ctx.Err() == nil {
			m.conn.event("client_prompt_ended", M{"call_id": id, "reason": reason})
		}
	}
}

func validatePrompt(prompt, result M) error {
	if len(result) != 1 {
		return bad("Expected one answer to the prompt")
	}
	if flag(result, "cancelled") {
		return nil
	}
	if _, ok := result["text"].(string); ok && (prompt["kind"] == "input" || flag(prompt, "allow_other")) {
		return nil
	}
	ids, ok := result["ids"].([]any)
	if !ok || prompt["kind"] != "pick" || !flag(prompt, "multiple") && len(ids) != 1 {
		return bad("The answer does not match this prompt")
	}
	choices := map[string]bool{}
	for _, item := range arr(prompt["items"]) {
		choices[str(obj(item), "id")] = true
	}
	for _, v := range ids {
		id, ok := v.(string)
		if !ok || !choices[id] {
			return bad("Select each item at most once from the offered choices")
		}
		delete(choices, id)
	}
	return nil
}

func (s *Server) prompt(origin *client, p M, timeout time.Duration, originOnly bool) (any, error) {
	sender := origin.conn
	answer := make(chan M, 1)
	round := &promptRound{prompt: obj(p["prompt"]), members: map[string]promptMember{}}
	for _, c := range s.clients {
		conn := c.conn
		if conn == nil || str(c.info, "kind") != "app" || originOnly && c != origin {
			continue
		}
		id := "call:" + uuid()
		stop := context.AfterFunc(conn.ctx, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if _, ok := round.members[id]; !ok {
				return
			}
			round.leave(id)
			if len(round.members) == 0 {
				answer <- nil
			}
		})
		round.members[id] = promptMember{c, conn, stop}
		if c.prompts == nil {
			c.prompts = map[string]*promptRound{}
		}
		c.prompts[id] = round
		conn.pending[id] = answer
		event := maps.Clone(p)
		event["call_id"] = id
		conn.event("client_prompt_requested", event)
	}
	if len(round.members) == 0 {
		return nil, unavailable("Connect an app to answer the prompt")
	}
	s.mu.Unlock()
	reason := "cancelled"
	defer func() { s.mu.Lock(); round.finish(reason) }()
	select {
	case response := <-answer:
		if response == nil {
			return nil, unavailable("All prompt recipients disconnected")
		}
		return replyValue(response)
	case <-sender.ctx.Done():
		return nil, unavailable("The requester disconnected")
	case <-time.After(timeout):
		reason = "timeout"
		return nil, failure("timeout", "The prompt expired", 504)
	}
}

func (s *Server) perform(c *client, a M) (result M, err error) {
	id, act := str(a, "client_id"), str(a, "action")
	if id == "" || act == "" || len(act) > 256 || num(a, "timeout_ms") < 0 || a["args"] != nil && obj(a["args"]) == nil {
		return nil, bad("Check the client, action, arguments and timeout")
	}
	target := s.clients[id]
	if target == nil {
		return nil, missing("client")
	}
	requester := M{"client_id": c.id, "principal": c.peer, "info": maps.Clone(c.info)}
	defer func() {
		event := M{"client_id": id, "action": act, "requester": requester, "outcome": "performed"}
		if err != nil {
			failure := wireError(err)
			delete(failure, "status")
			event["error"] = failure
			switch failure["code"] {
			case "timeout":
				event["outcome"] = "timeout"
			case "not_supported", "refused", "bad_request":
				event["outcome"] = "refused"
			default:
				event["outcome"] = "failed"
			}
		}
		s.emit("", "client_performed", event)
	}()
	conn := target.conn
	if conn == nil || target.waiting >= 16 {
		return nil, unavailable("The client is offline or its action queue is full")
	}
	if len(target.actions) > 0 {
		index := slices.IndexFunc(target.actions, func(v any) bool { return str(obj(v), "name") == act })
		if index < 0 {
			return nil, failure("not_supported", fmt.Sprintf("Action %q is absent from the client's action list", act), 400)
		}
		args := obj(a["args"])
		if args == nil {
			args = M{}
		}
		if e := validate(obj(obj(target.actions[index])["args"]), args, act); e != nil {
			return nil, e
		}
	}
	// Each caller owns a gate for its successor. Only the front of the
	// queue sends a request or starts the response timer.
	prev := target.performing
	gate := make(chan struct{})
	target.performing = gate
	defer func() {
		if target.performing == gate {
			target.performing = nil
		}
		close(gate)
	}()
	if prev != nil {
		target.waiting++
		s.mu.Unlock()
		select {
		case <-prev:
		case <-conn.ctx.Done():
		}
		s.mu.Lock()
		target.waiting--
	}
	if target.conn != conn || conn.ctx.Err() != nil {
		return nil, unavailable("The target connection changed while this request waited")
	}
	t := min(30000, num(a, "timeout_ms"))
	if t == 0 {
		t = 10000
	}
	p := maps.Clone(a)
	delete(p, "client_id")
	delete(p, "timeout_ms")
	p["requester"] = requester
	r, e := s.ask(target, "client_perform_requested", p, time.Duration(t)*time.Millisecond)
	if e != nil {
		return nil, e
	}
	result = M{"performed_by": id}
	if r != nil {
		result["result"] = r
	}
	return result, nil
}

// Wheel steps have no separate character and physical meanings. Use the
// same name for a shortcut, a bracketed key code and a client.key event.
func wheelShortcut(key string) string {
	switch key {
	case "wheelup", "wheel_up":
		return "wheelup"
	case "wheeldown", "wheel_down":
		return "wheeldown"
	case "wheelleft", "wheel_left":
		return "wheelleft"
	case "wheelright", "wheel_right":
		return "wheelright"
	}
	return ""
}

// shortcut normalizes recognized keys only. A client may know newer names,
// and must be able to remove an unknown key using its original spelling.
func shortcut(raw string) (string, bool) {
	parts := strings.Split(raw, "+")
	mods := map[string]bool{}
	for _, part := range parts[:len(parts)-1] {
		mod := strings.ToLower(part)
		switch mod {
		case "control":
			mod = "ctrl"
		case "option", "opt":
			mod = "alt"
		case "super", "command", "meta":
			mod = "cmd"
		case "ctrl", "shift", "alt", "cmd":
		default:
			return raw, false
		}
		if mods[mod] {
			return raw, false
		}
		mods[mod] = true
	}
	name := parts[len(parts)-1]
	physical := len(name) > 2 && name[0] == '[' && name[len(name)-1] == ']'
	key := name
	if physical {
		key = name[1 : len(name)-1]
		if strings.ContainsAny(key, " []>") {
			return raw, false
		}
	}
	key = strings.ToLower(key)
	if wheel := wheelShortcut(key); wheel != "" {
		name = wheel
	} else if !physical {
		switch key {
		case "escape":
			key = "esc"
		case "esc", "space", "enter", "tab", "backspace", "up", "down", "left", "right", "delete", "home", "end", "insert", "pageup", "pagedown":
		default:
			if utf8.RuneCountInString(key) != 1 && !(strings.HasPrefix(key, "f") && len(key) > 1 && len(key) <= 3 && strings.Trim(key[1:], "0123456789") == "") {
				return raw, false
			}
		}
		name = key
	}
	var b strings.Builder
	for _, mod := range []string{"ctrl", "shift", "alt", "cmd"} {
		if mods[mod] {
			b.WriteString(mod + "+")
		}
	}
	b.WriteString(name)
	return b.String(), true
}

func normalizeSequence(in []any) ([]any, bool) {
	out := make([]any, len(in))
	for i, key := range in {
		text, _ := key.(string)
		v, ok := shortcut(text)
		if !ok {
			return in, false
		}
		out[i] = v
	}
	return out, true
}

func validMode(name string) bool {
	return name != "root" && strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789_-") == ""
}

func (s *Server) keymap(c *client, a M) (M, error) {
	defaults := arr(a["defaults"])
	layers := slices.Clone(defaults)
	configured := []any{}
	if s.lua != nil {
		layers = append(layers, s.lua.layer)
		configured = append(configured, s.lua.actions...)
	}
	if c.script != nil {
		layers = append(layers, c.script.layer)
		configured = append(configured, c.script.actions...)
	}
	if simulatorEnabled() && !s.hasSimulatorOverride(c) {
		configured = append(configured, simulatorAction())
	}
	top := len(layers)
	layers = append(layers, arr(a["overrides"])...)
	names := map[string]bool{}
	modes := map[string]M{}
	declared := map[string]string{}
	bindings := []M{}
	warnings := []M{}
	warn := func(b M, msg string) {
		w := M{"severity": "warning", "message": msg, "source": b["source"]}
		var sequence []string
		for _, v := range arr(b["keys"]) {
			sequence = append(sequence, fmt.Sprint(v))
		}
		if len(sequence) > 0 {
			w["key"] = strings.Join(sequence, " ")
		}
		for _, k := range []string{"mode", "action"} {
			if str(b, k) != "" {
				w[k] = b[k]
			}
		}
		warnings = append(warnings, w)
	}
	modeInfo := func(name string) M {
		if modes[name] == nil {
			modes[name] = M{"name": name, "exclusive": false}
		}
		return modes[name]
	}
	for i, v := range layers {
		layer := obj(v)
		name := str(layer, "name")
		builtIn := i < len(defaults)
		userLayer := builtIn || i >= top
		if userLayer {
			if name == "" || strings.Contains(name, ":") || names[name] {
				return nil, bad("Each shortcut layer needs a distinct name without colons")
			}
			names[name] = true
		}
		for _, r := range arr(layer["removals"]) {
			rem := maps.Clone(obj(r))
			if rem == nil {
				return nil, bad("Invalid shortcut removal")
			}
			if userLayer || str(rem, "source") == "" {
				rem["source"] = name
			}
			mode := str(rem, "mode")
			action := str(rem, "action")
			if !validMode(mode) {
				return nil, bad("Invalid mode name " + mode)
			}
			keys, readable := normalizeSequence(arr(rem["keys"]))
			rem["keys"] = keys
			if len(keys) == 0 {
				if mode == "" || action != "" {
					return nil, bad("To clear an entire mode supply only its name")
				}
				delete(modes, mode)
				delete(declared, mode)
				bindings = slices.DeleteFunc(bindings, func(b M) bool { return str(b, "mode") == mode })
				continue
			}
			before := len(bindings)
			bindings = slices.DeleteFunc(bindings, func(b M) bool {
				return str(b, "mode") == mode && reflect.DeepEqual(keys, b["keys"]) && (action == "" || b["action"] == action)
			})
			if mode != "" && action == "" {
				info := modeInfo(mode)
				blocked := arr(info["blocked"])
				if !slices.ContainsFunc(blocked, func(seq any) bool { return reflect.DeepEqual(seq, keys) }) {
					info["blocked"] = append(blocked, keys)
				}
			} else if before == len(bindings) && readable && !builtIn {
				warn(rem, "No matching shortcut was available to remove")
			}
		}
		for _, d := range arr(layer["modes"]) {
			declaration := obj(d)
			mode := str(declaration, "name")
			if !validMode(mode) || mode == "" {
				return nil, bad("Mode declarations need a valid name")
			}
			modeInfo(mode)["exclusive"] = flag(declaration, "exclusive")
			declared[mode] = name
		}
		for _, v := range arr(layer["bindings"]) {
			b := maps.Clone(obj(v))
			if b == nil || len(arr(b["keys"])) == 0 || str(b, "action") == "" {
				return nil, bad("Shortcut bindings need keys and an action")
			}
			if userLayer || str(b, "source") == "" {
				b["source"] = name
			}
			mode := str(b, "mode")
			if !validMode(mode) {
				return nil, bad("Invalid mode name " + mode)
			}
			b["keys"], _ = normalizeSequence(arr(b["keys"]))
			bindings = append(bindings, b)
			if mode != "" {
				modeInfo(mode)
			}
		}
	}
	// Highest priority first, retaining fallback actions for the client.
	slices.Reverse(bindings)
	offers := arr(a["actions"])
	known := map[string]M{"client.key.forward": nil}
	for _, v := range offers {
		known[str(obj(v), "name")] = nil
	}
	for _, actions := range [][]any{configured, s.actions} {
		for _, v := range actions {
			known[str(obj(v), "name")] = obj(v)
		}
	}
	defaultSource := map[string]bool{}
	for _, v := range defaults {
		defaultSource[str(obj(v), "name")] = true
	}
	type stack struct{ mode, key string }
	first := map[stack]M{}
	warned := map[stack]bool{}
	used := map[string]bool{}
	for _, b := range bindings {
		mode, action := str(b, "mode"), str(b, "action")
		used[mode] = true
		keys := arr(b["keys"])
		key := stack{mode, fmt.Sprint(keys[0])}
		isDefault := defaultSource[str(b, "source")]
		if above := first[key]; above == nil {
			first[key] = b
		} else if (len(keys) > 1) != (len(arr(above["keys"])) > 1) && !warned[key] && !(isDefault && defaultSource[str(above, "source")]) {
			warn(b, "A higher priority shortcut uses this key differently as a sequence or a single key")
			warned[key] = true
		}
		if isDefault {
			continue
		}
		if action == "client.mode.enter" && modes[str(obj(b["args"]), "name")] == nil {
			warn(b, "The requested shortcut mode is undefined")
		}
		if len(offers) == 0 {
			continue
		}
		descriptor, ok := known[action]
		if !ok {
			warn(b, "The action is unavailable to this client")
			continue
		}
		if descriptor == nil {
			continue
		}
		args := b["args"]
		if args == nil {
			args = M{}
		}
		if schema := obj(descriptor["args"]); schema != nil {
			if err := validate(schema, args, action); err != nil {
				warn(b, err.Error())
			}
		} else if descriptor["kind"] == "block" && b["args"] != nil {
			warn(b, "This block action takes no arguments")
		}
	}
	result := M{"bindings": bindings, "diagnostics": warnings, "config": s.config}
	if len(modes) > 0 {
		sorted := []M{}
		for _, mode := range slices.Sorted(maps.Keys(modes)) {
			if source := declared[mode]; source != "" && !used[mode] {
				warn(M{"mode": mode, "source": source}, "The declared mode has no shortcuts")
			}
			sorted = append(sorted, modes[mode])
		}
		result["modes"] = sorted
		result["diagnostics"] = warnings
	}
	switch str(a, "server_actions") {
	case "none":
	case "configured":
		result["actions"] = configured
	default:
		result["actions"] = append(configured, s.actions...)
	}
	if a["actions"] != nil {
		c.actions = offers
	}
	return result, nil
}
