package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	ws "github.com/coder/websocket"

	"github.com/kitknox/rootplex/internal/wire"
)

type client struct {
	actionQueue
	id, token, connected, scope string
	info, peer                  M
	actions                     []any
	script                      *script
	attached                    map[string]string
	lost                        time.Time
	conn                        *connectionState
}
type connectionState struct {
	watches     map[string]*fileWatch
	ctx         context.Context
	cancel      context.CancelFunc
	seq         int
	out         chan []byte
	queued      atomic.Int64
	pending     map[string]chan M
	inFlight    sync.Map
	lastOrdered string
	revision    int
	overload    func()
}

func (s *Server) accept(w http.ResponseWriter, r *http.Request, protos ...string) *ws.Conn {
	if !s.allowBrowserHost(r) {
		http.Error(w, "Browser origin is not enabled for this listener", http.StatusForbidden)
		return nil
	}
	found := false
	for _, raw := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, v := range strings.Split(raw, ",") {
			name := strings.TrimSpace(v)
			if strings.HasPrefix(name, wire.AccountPrefix) {
				http.Error(w, "Choose an account through a login gateway", http.StatusBadRequest)
				return nil
			}
			found = found || slices.Contains(protos, name)
		}
	}
	if !found {
		http.Error(w, "Supported subprotocol required", 400)
		return nil
	}
	opts := ws.AcceptOptions{Subprotocols: protos, OriginPatterns: s.cfg.Origins}
	if slices.Contains(protos, control) {
		opts.CompressionMode = ws.CompressionNoContextTakeover
		opts.CompressionThreshold = 512
	}
	conn, err := ws.Accept(w, r, &opts)
	if err != nil {
		return nil
	}
	return conn
}

func (s *Server) control(w http.ResponseWriter, r *http.Request, p M) {
	socket := s.accept(w, r, control)
	if socket == nil {
		return
	}
	defer socket.CloseNow()
	socket.SetReadLimit(512)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first, done := context.WithTimeout(ctx, time.Second*5)
	kind, b, e := socket.Read(first)
	done()
	if e != nil {
		return
	}
	if kind != ws.MessageText {
		socket.Close(ws.StatusUnsupportedData, "Send the greeting as a text message")
		return
	}
	if !utf8.Valid(b) {
		socket.Close(ws.StatusInvalidFramePayloadData, "The greeting must be UTF-8")
		return
	}
	var h M
	if json.Unmarshal(b, &h) != nil || str(h, "type") != "hello" || len(b) >= 512 {
		socket.Close(1002, "Expected a JSON hello as the first message")
		return
	}
	for _, key := range []string{"api_revision", "api_min_revision"} {
		if v, ok := h[key]; ok && v != float64(num(h, key)) {
			socket.Close(1002, "Revision must be a number")
			return
		}
	}
	rev := num(h, "api_revision")
	if num(h, "api_min_revision") > Revision || num(h, "api_min_revision") < 0 || rev < num(h, "api_min_revision") {
		socket.Close(1008, "incompatible API revision")
		return
	}
	socket.SetReadLimit(maxMessage)
	l := &connectionState{ctx: ctx, cancel: cancel, revision: min(rev, Revision), out: make(chan []byte, 2048), pending: map[string]chan M{}}
	l.overload = sync.OnceFunc(func() {
		go socket.Close(ws.StatusPolicyViolation, "The client is falling behind the output queue")
	})
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return
	}
	var c *client
	if t := str(h, "reconnect_token"); t != "" {
		for _, cl := range s.clients {
			if cl.token == t && principal(p) == principal(cl.peer) && (cl.lost.IsZero() || time.Since(cl.lost) < time.Minute) {
				c = cl
				break
			}
		}
	}
	resumed := c != nil
	info := obj(h["client"])
	if info == nil {
		info = M{}
	}
	for _, key := range []string{"name", "version"} {
		if v := str(info, key); len(v) > 256 {
			v = v[:256]
			for !utf8.ValidString(v) {
				v = v[:len(v)-1]
			}
			info[key] = v
		}
	}
	if !resumed {
		c = &client{id: "client:" + uuid(), peer: p, connected: stamp(), info: info, attached: map[string]string{}}
		s.clients[c.id] = c
		s.order = append(s.order, c.id)
	} else if c.conn != nil {
		c.conn.cancel()
	}
	c.token = token()
	c.conn = l
	if !resumed {
		c.scope = ""
	}
	c.lost = time.Time{}
	l.send(M{"type": "welcome", "protocol": control, "limits": M{"max_message_bytes": maxMessage}, "client": M{"id": c.id, "reconnect_token": c.token, "resumed": resumed}, "api_revision": l.revision, "api_server_revision": Revision})
	if resumed {
		if !reflect.DeepEqual(c.info, info) {
			c.info = info
			s.emit("", "client_changed", M{"client": c.view()})
		}
		s.connectionChanged(c)
		s.model.Resume(c.id)
	} else {
		s.emit("", "client_joined", M{"client": c.view()})
	}
	s.mu.Unlock()
	var timedOut atomic.Bool
	defer func() {
		cancel()
		s.mu.Lock()
		defer s.mu.Unlock()
		if c.conn != l {
			return
		}
		c.conn = nil
		c.lost = time.Now()
		if ws.CloseStatus(e) >= 1000 && !timedOut.Load() || (len(c.attached) == 0 && c.scope == "" && c.script == nil) {
			s.evict(c)
		} else {
			s.connectionChanged(c)
			s.model.Lost(c.id)
		}
	}()
	go ping(ctx, socket, &timedOut)
	go func() {
		defer cancel()
		for {
			select {
			case data := <-l.out:
				l.queued.Add(-int64(len(data)))
				if socket.Write(ctx, ws.MessageText, data) != nil {
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	// Only input and ordered layout changes share a FIFO. A prompt or a
	// slow transfer must not prevent the client from inspecting its view.
	requests := make(chan M, 128)
	parallel := make(chan struct{}, 128)
	go func() {
		for {
			select {
			case req := <-requests:
				s.process(c, l, req)
			case <-ctx.Done():
				return
			}
		}
	}()
	for {
		kind, b, e = socket.Read(ctx)
		if e != nil {
			return
		}
		var req M
		if kind != ws.MessageText {
			socket.Close(1003, "Only text messages are valid here")
			return
		}
		if !utf8.Valid(b) {
			socket.Close(1007, "JSON must use UTF-8")
			return
		}
		if json.Unmarshal(b, &req) != nil || str(req, "type") == "" {
			socket.Close(1002, "Missing message type or malformed JSON")
			return
		}
		if str(req, "type") != "request" {
			continue
		}
		id := str(req, "id")
		if id == "" || str(req, "method") == "" {
			socket.Close(1002, "Both id and method must be nonempty strings")
			return
		}
		if _, exists := l.inFlight.LoadOrStore(id, true); exists {
			socket.Close(1002, "That request ID is still pending")
			return
		}
		if str(req, "method") == "client.reply" {
			s.process(c, l, req)
			continue
		}
		if !orderedMethod(str(req, "method")) {
			select {
			case parallel <- struct{}{}:
				go func() {
					defer func() { <-parallel }()
					s.process(c, l, req)
				}()
			case <-ctx.Done():
				return
			default:
				socket.Close(ws.StatusTryAgainLater, "Too many calls are still running")
				return
			}
			continue
		}
		select {
		case requests <- req:
		case <-ctx.Done():
			return
		default:
			socket.Close(1013, "too many queued calls")
			return
		}
	}
}

func orderedMethod(method string) bool {
	switch method {
	case "block.close", "block.event", "client.action", "client.key", "client.undo_close",
		"focus_history.reverse", "session.close_layer", "session.close_window",
		"session.detach_block", "session.disown_block", "session.float_block", "session.focus_block",
		"session.focus_direction", "session.focus_next_pane", "session.focus_next_window",
		"session.focus_previous_pane", "session.focus_previous_window", "session.focus_window",
		"session.move_block", "session.move_window", "session.new_layer", "session.new_split",
		"session.new_window", "session.own_block", "session.set_layer_state", "session.swap_blocks",
		"session.transfer_window", "session.zoom_block":
		return true
	}
	return false
}

// Negotiate at the wire boundary. Server-side actions and the discovery
// catalog always use current shapes, including on an older connection.
var methodRevision = map[string]int{
	termCreator + ".input":                  35,
	termCreator + ".drop":                   49,
	"server.plugin_restart":                 44,
	termCreator + ".modes":                  3,
	termCreator + ".blob_read":              6,
	"session.set_layer_state":               9,
	termCreator + ".upload_begin":           11,
	termCreator + ".download_begin":         13,
	wire.Tunnel + ".info":                   14,
	termCreator + ".ports":                  15,
	"focus_history.reverse":                 19,
	"client.undo_close":                     20,
	"session.transfer_window":               22,
	fsCreator + ".upload_begin":             23,
	fsCreator + ".download_begin":           23,
	termCreator + ".program_resume_records": 24,
	"server.pairing.open":                   30,
	"server.pairing.close":                  30,
	"server.pairing.remove":                 30,
	"server.pairing.confirm":                30,
	"server.pairing.reject":                 30,
}

func legacyRequest(rev int, method string, a M) error {
	if need := methodRevision[method]; rev < need {
		return failure("revision_too_low", fmt.Sprintf("%s requires API revision %d or newer", method, need), 400)
	}
	switch method {
	case "session.bootstrap":
		if rev < 8 {
			delete(a, "data_tickets")
		}
	case "session.create", "session.new_block", "session.new_window", "session.new_layer", "session.new_split":
		if rev < 26 {
			delete(a, "idempotency_key")
		}
	case "block.close", "session.close_window", "session.destroy":
		if _, set := a["undoable_for_secs"]; rev < 33 && set {
			return failure("revision_too_low", "undoable_for_secs requires revision 33. Use undoable on revisions 20 through 32.", 400)
		}
		if rev < 20 {
			delete(a, "undoable")
		}
	case "data.connect":
		if rev < 46 {
			delete(a, "channel_nonce")
		}
	case termCreator + ".format":
		if rev < 37 {
			delete(obj(a["args"]), "area")
		}
	}
	return nil
}

// Only trim per-request copies. A newer client may share the same server.
func legacyBlock(rev int, b M) {
	if rev < 36 {
		delete(b, "layer_id")
	}
	if rev < 47 {
		delete(b, "ui")
	}
	if rev < 49 {
		delete(b, "drop")
	}
}

func legacyResult(rev int, method string, result M) {
	view := func(v M) {
		if rev >= 49 {
			return
		}
		windows, _ := v["windows"].([]M)
		for _, w := range windows {
			if rev < 21 {
				delete(w, "tiled_zoomed_block_id")
			}
			layers, _ := w["layers"].([]M)
			for _, layer := range layers {
				if rev < 9 {
					delete(layer, "state")
				}
				blocks, _ := layer["blocks"].([]M)
				for _, block := range blocks {
					legacyBlock(rev, block)
				}
			}
		}
	}
	status := func(v M) {
		if rev < 44 {
			delete(v, "plugins")
			delete(v, "plugins_generation")
		}
		if rev < 2 {
			delete(v, "api_revision")
		}
		if rev < 12 {
			delete(v, "listeners")
		}
		if rev < 30 {
			delete(v, "pairing")
		}
	}
	switch method {
	case "server.status":
		status(result)
	case "session.describe_block":
		legacyBlock(rev, obj(result["block"]))
	case "session.list_blocks":
		blocks, _ := result["blocks"].([]M)
		for _, b := range blocks {
			legacyBlock(rev, b)
		}
	case "target.resolve", "target.complete":
		for _, key := range []string{"results", "completions"} {
			entries, _ := result[key].([]M)
			for _, entry := range entries {
				legacyBlock(rev, obj(entry["target"]))
				candidates, _ := entry["candidates"].([]M)
				for _, b := range candidates {
					legacyBlock(rev, b)
				}
			}
		}
	case termCreator + ".program_resume_records":
		// Only publish trusted executable paths at the verified current revision.
		if rev >= 57 {
			return
		}
		records, _ := result["records"].([]M)
		for i, r := range records {
			records[i] = maps.Clone(r)
			delete(records[i], "program_path")
		}
	case "session.view":
		view(result)
	case "session.attach":
		view(obj(result["view"]))
	case "session.bootstrap":
		status(obj(result["server_status"]))
		view(obj(obj(result["selected_session"])["view"]))
		attached, _ := result["attached_sessions"].([]M)
		for _, entry := range attached {
			view(obj(entry["view"]))
		}
	}
}

func (s *Server) process(c *client, l *connectionState, req M) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || c.conn != l {
		return
	}
	resp := M{"type": "response", "id": req["id"], "seq": l.seq}
	method := str(req, "method")
	previous := l.lastOrdered
	if orderedMethod(method) {
		l.lastOrdered = str(req, "id")
	}
	defer func() {
		if r := recover(); r != nil {
			log.Printf("handling %s: %v", str(req, "method"), r)
			resp["error"] = wireError(failure("internal", "internal server error", 500))
		}
		l.inFlight.Delete(req["id"])
		l.send(resp)
	}()
	a := obj(req["payload"])
	if a == nil {
		if req["payload"] != nil {
			resp["error"] = wireError(bad("Use an object for request arguments"))
			return
		}
		a = M{}
	}
	effective := method
	if l.revision < Revision {
		if method == "block.method" {
			if b := s.model.Block(str(a, "session_id"), str(a, "block_id")); b != nil {
				effective = b.Creator + "." + str(a, "method")
			}
		} else if method == "client.action" && s.isBlockMethod(str(a, "action")) {
			effective = str(a, "action")
		}
		if err := legacyRequest(l.revision, effective, a); err != nil {
			resp["error"] = wireError(err)
			return
		}
	}
	result, e := s.call(c, method, a)
	if e != nil {
		resp["error"] = wireError(e)
	} else {
		if result == nil {
			result = M{}
		}
		if method == "client.action" && previous != "" {
			result["ordered_after"] = previous
		}
		if l.revision < Revision {
			if method == "client.action" && effective != method {
				legacyResult(l.revision, effective, obj(result["result"]))
			} else {
				legacyResult(l.revision, effective, result)
			}
		}
		resp["payload"] = result
	}
}

func (l *connectionState) send(v M) {
	b, err := json.Marshal(v)
	if err != nil || len(b) > maxMessage {
		if v["type"] == "event" {
			ev := obj(v["payload"])
			raw, _ := json.Marshal(ev)
			meta := M{"event_type": ev["type"], "size": len(raw)}
			if ev["type"] == "session_event" {
				p := obj(ev["payload"])
				meta["session_id"] = p["session_id"]
				inner := obj(p["event"])
				meta["event_type"] = inner["type"]
				if inner["type"] == "block_event" {
					body := obj(inner["payload"])
					meta["block_id"] = body["block_id"]
					meta["creator_name"] = body["creator_name"]
					meta["block_event_name"] = body["name"]
				}
			}
			b, _ = json.Marshal(M{"type": "event", "seq": v["seq"], "payload": M{"type": "event_dropped", "payload": meta}})
		} else {
			b, _ = json.Marshal(M{"type": "response", "id": v["id"], "seq": v["seq"], "error": wireError(failure("too_large", "response exceeds limit", 413))})
		}
	}
	if l.queued.Add(int64(len(b))) <= 8<<20 {
		select {
		case l.out <- b:
			return
		default:
		}
	}
	if l.overload != nil {
		l.overload()
	} else if l.cancel != nil {
		l.cancel()
	}
}

func (l *connectionState) event(name string, p M) {
	l.seq++
	l.send(M{"type": "event", "seq": l.seq, "payload": M{"type": name, "payload": p}})
}

func (c *client) wantsEvent(sid, name string, p M) bool {
	if c.conn == nil {
		return false
	}
	if name == "plugins_changed" || name == "block_creators_changed" {
		return c.conn.revision >= 44
	}
	if c.scope == "all" {
		return true
	}
	if sid != "" {
		return c.attached[sid] != "" || c.scope == "session" && name != "block_event"
	}
	switch name {
	case "keymap_changed", "hosts_changed":
		return true
	case "session_destroyed":
		return c.scope == "session" || c.attached[str(p, "session_id")] != ""
	case "session_created", "session_moved", "tailscale_status_changed":
		return c.scope == "session"
	default:
		return false
	}
}

func (s *Server) sessionClosing(sid string) {
	for _, id := range s.order {
		if c := s.clients[id]; c.attached[sid] != "" {
			s.emit(sid, "client_disconnected", M{"client_id": c.id, "principal": c.peer})
		}
	}
}

func (s *Server) emit(sid, name string, p M) {
	s.scriptEvent(sid, name, p)
	for _, c := range s.clients {
		send := c.wantsEvent(sid, name, p)
		if name == "session_destroyed" && c.attached[str(p, "session_id")] != "" {
			s.releaseData(c.id, str(p, "session_id"))
			delete(c.attached, str(p, "session_id"))
		}
		if !send {
			continue
		}
		if sid == "" {
			c.conn.event(name, p)
		} else {
			fields := p
			if name == "block_created" || name == "block_closed" {
				if c.conn.revision < 36 {
					fields = M{"block_id": p["block_id"]}
				} else if c.conn.revision < 49 {
					fields = maps.Clone(p)
					legacyBlock(c.conn.revision, fields)
				}
			}
			c.conn.event("session_event", M{"session_id": sid, "event": M{"type": name, "payload": fields}})
		}
	}
}

func (c *client) view() M {
	m := M{"client_id": c.id, "principal": c.peer, "info": c.info, "connected_at": c.connected, "connection_state": "connected"}
	if len(c.attached) > 0 {
		m["session_ids"] = slices.Sorted(maps.Keys(c.attached))
	}
	if !c.lost.IsZero() {
		m["connection_state"] = "lost"
		m["connection_lost_at"] = c.lost
	}
	return m
}

func (s *Server) evict(c *client) {
	s.releaseData(c.id, "")
	for sid := range c.attached {
		s.detach(c, sid)
	}
	s.model.Disconnect(c.id)
	for _, b := range s.blocks {
		if b.term != nil {
			b.term.Forget(c.id)
		}
	}
	delete(s.clients, c.id)
	s.order = slices.DeleteFunc(s.order, func(id string) bool { return id == c.id })
	if c.script != nil {
		c.script.close()
	}
	s.emit("", "client_left", M{"client_id": c.id})
}

func (s *Server) detach(c *client, sid string) {
	if c.attached[sid] == "" {
		return
	}
	delete(c.attached, sid)
	s.releaseData(c.id, sid)
	s.model.Detach(c.id, sid)
	s.emit(sid, "client_disconnected", M{"client_id": c.id, "principal": c.peer})
}

func (s *Server) attach(c *client, sid string) {
	if c.attached[sid] != "" {
		return
	}
	c.attached[sid] = stamp()
	s.emit(sid, "client_connected", M{"client_id": c.id, "principal": c.peer, "connected_at": c.attached[sid]})
}

func (s *Server) bootstrap(c *client, a M, allOnly bool) (M, error) {
	scope := str(a, "event_scope")
	if scope != "session" && scope != "all" {
		return nil, bad("invalid event_scope")
	}
	if len(arr(a["data_tickets"])) > 8 {
		return nil, bad("too many ticket kinds")
	}
	for _, spec := range arr(a["data_tickets"]) {
		t := obj(spec)
		if str(t, "creator_name") == "" {
			return nil, bad("Name a creator for each requested ticket")
		}
		if err := validateDataRef(str(t, "data_ref_id"), str(t, "subprotocol")); err != nil {
			return nil, err
		}
	}
	c.scope = scope
	all := M{"sessions": s.model.List()}
	if allOnly {
		return all, nil
	}
	r := M{"client_id": c.id, "server_status": s.status(c), "attach_all": all, "selected_session": nil}
	ids := arr(a["attach_session_ids"])
	multi := ids != nil
	if !multi && len(s.model.Sessions) > 0 {
		id := str(a, "preferred_session_id")
		if s.model.Session(id) == nil {
			id = s.model.Sessions[0].ID
		}
		ids = []any{id}
	}
	attached := []M{}
	tickets := []M{}
	seen := map[string]bool{}
	for _, v := range ids {
		id := v.(string)
		sess := s.model.Session(id)
		if sess == nil || seen[id] {
			continue
		}
		seen[id] = true
		s.attach(c, id)
		entry := M{"session": sess.Summary(), "view": sess.View()}
		if multi {
			attached = append(attached, entry)
		} else {
			r["selected_session"] = entry
		}
		for _, spec := range arr(a["data_tickets"]) {
			t := obj(spec)
			for _, b := range sess.Blocks {
				if b.Creator != str(t, "creator_name") || sess.WindowID(b.ID) == "" || s.blocks[b.ID] == nil || s.blocks[b.ID].term == nil {
					continue
				}
				ticket := s.issue(c, id, b.ID, str(t, "data_ref_id"), str(t, "subprotocol"), transferJob{})
				if proto := str(t, "subprotocol"); proto != "" {
					ticket["subprotocol"] = proto
				}
				ticket["session_id"] = id
				ticket["block_id"] = b.ID
				ticket["data_ref_id"] = t["data_ref_id"]
				tickets = append(tickets, ticket)
			}
		}
	}
	if multi {
		r["attached_sessions"] = attached
	}
	if len(tickets) > 0 {
		r["data_tickets"] = tickets
	}
	return r, nil
}

func (s *Server) connectionChanged(c *client) {
	for sid := range c.attached {
		view := M{"client_id": c.id, "principal": c.peer, "connection_state": "connected"}
		if !c.lost.IsZero() {
			view["connection_state"] = "lost"
			view["connection_lost_at"] = c.lost
		}
		s.emit(sid, "client_connection_changed", view)
	}
}

func ping(ctx context.Context, c *ws.Conn, timedOut *atomic.Bool) {
	tick := time.NewTicker(120 * time.Second)
	defer tick.Stop()
	missed := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		timeout, cancel := context.WithTimeout(ctx, 60*time.Second)
		err := c.Ping(timeout)
		cancel()
		if err == nil {
			missed = 0
			continue
		}
		missed++
		if missed == 3 {
			if timedOut != nil {
				timedOut.Store(true)
			}
			c.Close(1001, "No replies to server pings")
			return
		}
	}
}
