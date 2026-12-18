package server

import (
	"context"
	"maps"
	"os"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/kitknox/rootplex/internal/layout"
	"github.com/kitknox/rootplex/internal/simulator"
	"github.com/kitknox/rootplex/internal/transfer"
	"github.com/kitknox/rootplex/internal/wire"
)

func (s *Server) status(c *client) M {
	tail := maps.Clone(s.networks["tailscale"].status())
	if !isLocal(c.peer) {
		delete(tail, "auth_url")
	}
	status := M{
		"instance_id":   s.instance,
		"host_id":       s.host,
		"pid":           os.Getpid(),
		"started_at":    s.started,
		"api_revision":  Revision,
		"session_count": len(s.model.Sessions),
		"config":        M{"generation": s.config["generation"], "hash": s.config["hash"]},
		"exit_empty":    s.cfg.ExitEmpty,
		"listeners":     s.listeners,
		"tailscale":     tail,
	}
	if len(s.plugins) > 0 {
		plugins := []M{}
		for _, name := range slices.Sorted(maps.Keys(s.plugins)) {
			plugins = append(plugins, M{"name": name, "creators": []string{name}})
		}
		status["plugins"] = plugins
	}
	if s.catalog.generation > 0 {
		status["plugins_generation"] = s.catalog.generation
	}
	if s.rexListener != nil {
		status["listeners"] = append(slices.Clip(s.listeners), M{"endpoint": s.cfg.RexSocket, "transport": "unix", "admission": "peer_credentials", "addresses": []string{s.cfg.RexSocket}, "primary": false})
	}
	if r := s.rexTail; r != nil && r.listener != nil {
		status["listeners"] = append(status["listeners"].([]M), r.info)
	}
	if isLocal(c.peer) {
		status["pairing"] = s.networks["pairing"].status()
	}
	return status
}

func (s *Server) call(c *client, method string, a M) (M, error) {
	desc := s.byName[method]
	if desc == nil {
		return nil, unknown(method)
	}
	local := isLocal(c.peer)
	if flag(desc, "local") && !local {
		return nil, failure("internal", "Connect through the local socket to run this method", 403)
	}
	// Lua actions call this method directly, without a wire revision.
	// Normalize old close arguments here so scripts and clients agree.
	switch method {
	case "block.close", "session.close_window", "session.destroy":
		if raw, set := a["undoable"]; set {
			undo, ok := raw.(bool)
			if !ok {
				return nil, bad("undoable must be a boolean")
			}
			if _, both := a["undoable_for_secs"]; both {
				return nil, bad("choose one undo option")
			}
			a = maps.Clone(a)
			delete(a, "undoable")
			if undo {
				a["undoable_for_secs"] = float64(60)
			}
		}
	}
	schema := obj(desc["input_schema"])
	// Clients may round-trip fields from newer versions, and remove
	// without an ID is an idempotent no-op.
	switch method {
	case "hosts.put":
		schema = maps.Clone(schema)
		fields := maps.Clone(obj(schema["properties"]))
		record := maps.Clone(obj(fields["host"]))
		record["additionalProperties"] = true
		fields["host"] = record
		schema["properties"] = fields
	case "hosts.remove":
		schema = maps.Clone(schema)
		delete(schema, "required")
	}
	if e := validate(schema, a, method); e != nil {
		return nil, e
	}
	if method == "client.action" {
		if e := s.validateAction(a); e != nil {
			return nil, e
		}
	}
	sid := str(a, "session_id")
	sess := s.model.Session(sid)
	switch method {
	case "server.version":
		return wire.VersionInfo(), nil
	case "server.status":
		return s.status(c), nil
	case "server.whoami":
		r := M{"principal": c.peer}
		if u, e := user.Current(); e == nil {
			r["account"] = u.Username
		}
		return r, nil
	case "server.rex":
		return s.rexMode(a)
	case "server.stop":
		if flag(a, "if_idle") && (len(s.clients) > 1 || len(s.model.Sessions) > 0) {
			return nil, conflict("server is in use")
		}
		s.closing = true
		time.AfterFunc(100*time.Millisecond, s.Stop)
		return M{}, nil
	case "server.config_reload":
		if e := s.reload(); e != nil {
			return nil, e
		}
		s.emit("", "keymap_changed", s.config)
		return M{"generation": s.config["generation"], "diagnostics": s.lua.diagnostics}, nil
	case "server.apple.grant_file_access":
		if len(arr(a["files"])) > 256 {
			return nil, bad("a file access request can contain up to 256 paths")
		}
		return appleGrant(a), nil
	case "server.apple.privacy_status":
		return applePrivacy(), nil
	case "help.all":
		h := s.discovery(local, false)
		delete(h, "http")
		return h, nil
	case "server.plugin_restart":
		// Executables are started for each call. Refresh their descriptions now
		// and keep the current catalog and live block state if validation fails.
		if s.plugins[str(a, "name")] == "" {
			return nil, failure("plugin_not_found", "No such block plugin", 404)
		}
		s.mu.Unlock()
		defer s.mu.Lock()
		return M{}, s.reloadPlugins(context.Background(), true)
	case "block_creator.list":
		rev := Revision
		if c.conn != nil {
			rev = c.conn.revision
		}
		return s.creatorList(rev), nil
	case "hosts.list", "hosts.put", "hosts.remove":
		return s.hostCall(method, a)
	case "client.reply":
		return s.reply(c, a)
	case "client.list", "session.list_clients":
		if method == "session.list_clients" && sess == nil {
			return nil, failure("session_not_found", "No live session has that ID", 404)
		}
		if method == "session.list_clients" && c.attached[sid] == "" && c.scope == "" {
			return nil, conflict("Attach before listing a session's clients")
		}
		out := []M{}
		kinds := arr(a["kinds"])
		for _, id := range s.order {
			other := s.clients[id]
			if sid != "" && other.attached[sid] == "" || len(kinds) > 0 && !slices.Contains(kinds, any(str(other.info, "kind"))) {
				continue
			}
			view := other.view()
			if method == "session.list_clients" {
				view["connected_at"] = other.attached[sid]
				delete(view, "session_ids")
			}
			out = append(out, view)
		}
		return M{"clients": out}, nil
	case "client.set_label":
		label := strings.TrimSpace(str(a, "label"))
		if len(label) > 64 || strings.IndexFunc(label, unicode.IsControl) >= 0 {
			return nil, bad("Choose a printable client label of at most 64 bytes")
		}
		if label != str(c.info, "label") {
			if label == "" {
				delete(c.info, "label")
			} else {
				c.info["label"] = label
			}
			s.emit("", "client_changed", M{"client": c.view()})
		}
		return M{}, nil
	case "client.inspect":
		target := s.clients[str(a, "client_id")]
		if target == nil {
			return nil, missing("client")
		}
		return M{"client": target.view(), "actions": target.actions}, nil
	case "client.perform":
		return s.perform(c, a)
	case "client.keymap":
		return s.keymap(c, a)
	case "client.set_script":
		return s.setScript(c, a)
	case "session.attach_all", "session.bootstrap":
		return s.bootstrap(c, a, method == "session.attach_all")
	case "session.detach":
		s.detach(c, sid)
		return M{}, nil
	case "session.create", "session.list", "client.undo_close", "target.resolve", "target.complete", "focus_history.reverse":
		return s.model.Call(c.id, method, a)
	}
	for k, n := range s.networks {
		if strings.HasPrefix(method, "server."+k+".") {
			if k == "pairing" {
				s.mu.Unlock()
				defer s.mu.Lock()
			}
			return n.call(method, a)
		}
	}
	if method == "client.action" && (sid == "" || str(a, "server") != "") {
		return s.runAction(c, a)
	}
	if sid == "" {
		return nil, bad("session_id required")
	}
	if sess == nil {
		return nil, failure("session_not_found", "No live session has that ID", 404)
	}
	if method == "session.attach" {
		s.attach(c, sid)
		return M{"client_id": c.id, "view": sess.View()}, nil
	}
	if c.attached[sid] == "" {
		if c.scope == "" || method == "data.connect" {
			return nil, conflict("attach to the session first")
		}
		if method == "session.own_block" || method == "session.disown_block" {
			return nil, bad("Only a client attached to this session can change ownership")
		}
	}
	bid := str(a, "block_id")
	if bid == "" && (method == "client.key" || method == "client.action") {
		if w := sess.Window(""); w != nil {
			bid = w.Focused
			a["block_id"] = bid
		}
	}
	switch method {
	case "session.help":
		return s.discovery(local, true), nil
	case "client.action":
		if a["action"] == simulator.Action && simulatorEnabled() && !s.hasSimulatorOverride(c) {
			return s.openSimulator(c, a)
		}
		if !strings.Contains(str(a, "action"), ".") {
			return s.runAction(c, a)
		}
		if !s.isBlockMethod(str(a, "action")) {
			return nil, missing("action")
		}
		result, e := s.blockCall(c, sess, bid, str(a, "action"), a)
		return M{"client_actions": []any{}, "result": result}, e
	case "client.key":
		if handled, e := s.handleKey(c, a); handled || e != nil {
			return M{"handled": handled}, e
		}
		// A wheel step is only a shortcut. Programs get wheel input from
		// block.event, which carries the pointer position.
		if bid == "" || wheelShortcut(str(obj(a["key"]), "key")) != "" {
			return M{"handled": false}, nil
		}
		_, e := s.blockCall(c, sess, bid, method, a)
		return M{"handled": false}, e
	case "block.event", "block.method", "session.describe_block", "data.connect":
		return s.blockCall(c, sess, bid, method, a)
	}
	if s.isBlockMethod(method) {
		return s.blockCall(c, sess, bid, method, a)
	}
	r, e := s.model.Call(c.id, method, a)
	if e == nil && method == "session.transfer_window" {
		dst := s.model.Session(str(a, "to_session_id"))
		for _, b := range dst.Blocks {
			if b.Creator == termCreator && dst.WindowID(b.ID) == str(a, "window_id") {
				transfer.TerminalAgentPath(dst.ID, b.ID)
			}
		}
	}
	return r, e
}

func (s *Server) blockCall(c *client, sess *layout.Session, id, method string, a M) (M, error) {
	b := sess.Blocks[id]
	x := s.blocks[id]
	if b == nil || x == nil {
		return nil, missing("block")
	}
	switch method {
	case "session.describe_block":
		m := b.View()
		m["placement"] = "detached"
		if wid := sess.WindowID(id); wid != "" {
			m["placement"] = "placed"
			m["window_id"] = wid
			m["layer_id"] = sess.BlockLayer(id).ID
		}
		return M{"block": m, "api": s.byCreator[b.Creator]["api"]}, nil
	case "data.connect":
		proto := str(a, "subprotocol")
		ref := str(a, "data_ref_id")
		if err := validateDataRef(ref, proto); err != nil {
			return nil, err
		}
		var job transferJob
		if _, ok := a["channel_nonce"]; ok {
			nonce, err := strconv.ParseUint(str(a, "channel_nonce"), 10, 64)
			if err != nil || nonce == 0 {
				return nil, bad("channel_nonce must be a positive decimal uint64")
			}
			job.nonce = nonce
		}
		if x.term != nil && strings.HasPrefix(ref, "drop:") {
			pending, ok := s.tickets[ref]
			if !ok || pending.invalid || pending.client != c.id || pending.sid != sess.ID || pending.bid != id || pending.expired(time.Now()) {
				return nil, missing("drop item")
			}
			if proto != "" && proto != byteProto {
				return nil, bad("drop requires a byte stream")
			}
			delete(s.tickets, ref)
			pending.drop.NoteProgress()
			pending.nonce = job.nonce
			job = pending.transferJob
			proto = byteProto
		} else if x.term == nil {
			if x.files == nil || b.Creator == fsCreator {
				return nil, missing("data source")
			}
			_, f, e := x.files.Call(c.id, "connect", a)
			if e != nil {
				return nil, e
			}
			job.run = f
			job.ctx, job.cancel = context.WithCancel(context.Background())
		}
		return s.issue(c, sess.ID, id, ref, proto, job), nil
	case "client.key", "block.event":
		if x.term == nil {
			return nil, unsupported("block has no input")
		}
		if method == "client.key" {
			return x.term.CallFor(c.id, "key", obj(a["key"]))
		}
		return x.term.CallFor(c.id, "event", obj(a["event"]))
	case "block.method":
		method = b.Creator + "." + str(a, "method")
	}
	name, ok := strings.CutPrefix(method, b.Creator+".")
	if !ok {
		return nil, conflict("block creator mismatch")
	}
	spec := s.byName[method]
	if spec == nil {
		return nil, unknown(method)
	}
	args := obj(a["args"])
	if args == nil {
		if a["args"] != nil {
			return nil, bad("args must be an object")
		}
		args = M{}
	}
	if err := validate(obj(spec["args_schema"]), args, name); err != nil {
		return nil, err
	}
	if x.plugin {
		return s.pluginCall(x, b, c.id, name, args, spec)
	}
	if x.files == nil {
		if name == "set_step" && x.step != str(args, "step") {
			x.step = str(args, "step")
			b.Options["step"] = x.step
			x.generation++
			s.emit(sess.ID, "block_event", M{"block_id": id, "creator_name": b.Creator, "name": "step_changed", "payload": M{"generation": x.generation, "step": x.step}})
		}
		return M{"step": x.step, "generation": x.generation}, nil
	}
	if x.term != nil && name == "drop" {
		return s.terminalDrop(c, sess.ID, id, x.files, arr(args["items"]))
	}
	if x.term != nil && (name == "watch_file" || name == "unwatch_file") {
		return s.previewWatch(c, sess.ID, id, name, args)
	}
	if x.term != nil && name != "upload_begin" && name != "download_begin" && name != "list_dir" {
		return x.term.CallFrom(c.id, c.peer, name, args)
	}
	ctx, cancel := context.WithCancel(context.Background())
	result, run, e := func() (M, transfer.Stream, error) {
		s.mu.Unlock()
		defer s.mu.Lock()
		return x.files.CallContext(ctx, c.id, name, args)
	}()
	if s.blocks[id] != x || s.model.Block(sess.ID, id) != b || s.closing {
		cancel()
		return nil, missing("block")
	}
	if e != nil || run == nil {
		cancel()
		return result, e
	}
	if s.clients[c.id] != c || c.attached[sess.ID] == "" && c.scope == "" {
		cancel()
		return nil, conflict("The transfer lost its session attachment")
	}
	if result == nil {
		result = M{}
	}
	maps.Copy(result, s.issue(c, sess.ID, id, str(args, "ref"), byteProto, transferJob{run: run, ctx: ctx, cancel: cancel, download: name == "download_begin"}))
	return result, nil
}
