package server

import (
	"context"
	"encoding/json"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	ws "github.com/coder/websocket"

	"rootplex/internal/wire"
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
	ctx      context.Context
	cancel   context.CancelFunc
	seq      int
	out      chan []byte
	queued   atomic.Int64
	pending  map[string]chan M
	inFlight sync.Map
}

func (s *Server) accept(w http.ResponseWriter, r *http.Request, protos ...string) *ws.Conn {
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
	conn, err := ws.Accept(w, r, &ws.AcceptOptions{Subprotocols: protos, OriginPatterns: s.cfg.Origins, CompressionMode: ws.CompressionNoContextTakeover})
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
	var h M
	if e != nil || kind != ws.MessageText || json.Unmarshal(b, &h) != nil || str(h, "type") != "hello" || len(b) >= 512 {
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
	if num(h, "api_min_revision") > Revision || rev < 0 || rev < num(h, "api_min_revision") {
		socket.Close(1008, "incompatible API revision")
		return
	}
	socket.SetReadLimit(maxMessage)
	l := &connectionState{ctx: ctx, cancel: cancel, out: make(chan []byte, 2048), pending: map[string]chan M{}}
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
	if !resumed {
		info := obj(h["client"])
		if info == nil {
			info = M{}
		}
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
	l.send(M{"type": "welcome", "protocol": control, "limits": M{"max_message_bytes": maxMessage}, "client": M{"id": c.id, "reconnect_token": c.token, "resumed": resumed}, "api_revision": min(rev, Revision), "api_server_revision": Revision})
	if resumed {
		s.model.Resume(c.id)
		s.connectionChanged(c)
	} else {
		s.emit("", "client_joined", M{"client": c.view()})
	}
	s.mu.Unlock()
	defer func() {
		cancel()
		s.mu.Lock()
		defer s.mu.Unlock()
		if c.conn != l {
			return
		}
		c.conn = nil
		c.lost = time.Now()
		if ws.CloseStatus(e) >= 1000 || (len(c.attached) == 0 && c.scope == "" && c.script == nil) {
			s.evict(c)
		} else {
			s.model.Lost(c.id)
			s.connectionChanged(c)
		}
	}()
	go ping(ctx, socket)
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
	// Keep input in wire order while allowing a reply to unblock a running action.
	requests := make(chan M, 128)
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

func (s *Server) process(c *client, l *connectionState, req M) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || c.conn != l {
		return
	}
	resp := M{"type": "response", "id": req["id"], "seq": l.seq}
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
	result, e := s.call(c, str(req, "method"), a)
	if e != nil {
		resp["error"] = wireError(e)
	} else {
		if result == nil {
			result = M{}
		}
		resp["payload"] = result
	}
}

func (l *connectionState) send(v M) {
	b, err := json.Marshal(v)
	if err != nil || len(b) > maxMessage {
		if v["type"] == "event" {
			ev := obj(v["payload"])
			meta := M{"event_type": ev["type"]}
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
	if l.queued.Add(int64(len(b))) > 8<<20 {
		l.cancel()
		return
	}
	select {
	case l.out <- b:
	default:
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

func (s *Server) emit(sid, name string, p M) {
	s.scriptEvent(sid, name, p)
	for _, c := range s.clients {
		send := c.wantsEvent(sid, name, p)
		if name == "session_destroyed" {
			delete(c.attached, str(p, "session_id"))
		}
		if !send {
			continue
		}
		if sid == "" {
			c.conn.event(name, p)
		} else {
			c.conn.event("session_event", M{"session_id": sid, "event": M{"type": name, "payload": p}})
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
	for _, st := range s.streams {
		if st.client == c.id {
			s.endStream(st)
		}
	}
	for k, t := range s.tickets {
		if t.client == c.id {
			delete(s.tickets, k)
		}
	}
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
				if b.Creator != str(t, "creator_name") || sess.WindowID(b.ID) == "" {
					continue
				}
				ticket := s.issue(c, b.ID, str(t, "data_ref_id"), str(t, "subprotocol"), nil)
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
	s.emit("", "client_changed", M{"client": c.view()})
	for sid, start := range c.attached {
		view := c.view()
		view["connected_at"] = start
		delete(view, "session_ids")
		s.emit(sid, "client_connection_changed", view)
	}
}

func ping(ctx context.Context, c *ws.Conn) {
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
			c.Close(1001, "No replies to server pings")
			return
		}
	}
}
