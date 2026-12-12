package layout

import (
	"slices"
	"time"
)

type request struct{ principal, method, session, key string }

type response struct {
	result  obj
	expires time.Time
}

// Call accepts decoded API arguments. Validation that depends on live topology
// is done before changing any window or publishing any events.
func (m *Model) Call(client, method string, a obj) (obj, error) {
	switch method {
	case "session.list":
		return obj{"sessions": m.List()}, nil
	case "client.undo_close":
		return m.undo(client)
	case "focus_history.reverse":
		return m.reverse(client, a)
	case "target.resolve", "target.complete":
		return m.targets(method, a)
	case "session.create", "session.new_window", "session.new_layer", "session.new_block", "session.new_split":
		if key := str(a, "idempotency_key"); key != "" {
			if len(key) > 128 {
				return nil, invalid("idempotency_key exceeds 128 bytes")
			}
			k := request{m.principal(client), method, str(a, "session_id"), key}
			if cached, ok := m.retries[k]; ok && time.Now().Before(cached.expires) {
				return cached.result, nil
			}
			result, err := m.dispatch(client, method, a)
			if err == nil {
				if m.retries == nil {
					m.retries = make(map[request]response)
				}
				m.retries[k] = response{result, time.Now().Add(time.Minute)}
			}
			return result, err
		}
	}
	return m.dispatch(client, method, a)
}

func (m *Model) dispatch(client, method string, a obj) (obj, error) {
	if method == "session.create" {
		return m.create(a)
	}
	sid := str(a, "session_id")
	if sid == "" {
		return nil, invalid("session_id is required")
	}
	s := m.Session(sid)
	if s == nil {
		return nil, missing("session")
	}
	switch method {
	case "session.view":
		return s.View(), nil
	case "session.list_blocks":
		return s.listBlocks(), nil
	case "session.own_block", "session.disown_block":
		return m.claim(client, s, method, a)
	case "session.move":
		before := str(a, "before_session_id")
		target := m.Session(before)
		if before != "" && target == nil {
			return nil, missing("session")
		}
		if reorder(m.Sessions, s, target) {
			payload := obj{"session_id": sid}
			put(payload, "before_session_id", before)
			m.emit("", "session_moved", payload)
		}
		return obj{}, nil
	case "session.destroy":
		return m.destroy(client, s, a)
	}
	old := s.current()
	var result obj
	var changed bool
	var err error
	switch method {
	case "session.new_window", "session.new_layer", "session.new_block", "session.new_split":
		result, err = m.add(client, s, method, a, false)
		changed = method != "session.new_block"
	case "session.close_layer", "session.close_window", "block.close", "session.detach_block":
		result, changed, err = m.remove(client, s, method, a)
	default:
		result, changed, err = m.modify(client, s, method, a)
	}
	if err != nil {
		return nil, err
	}
	if changed {
		m.publish(client, s, old)
	} else if method == "session.focus_block" || method == "session.focus_window" {
		m.remember(client, s.current())
	}
	result["revision"] = s.Revision
	return result, nil
}

func (m *Model) create(a obj) (obj, error) {
	if over(m.MaxSessions, len(m.Sessions)+1) {
		return nil, conflict("session limit reached")
	}
	sid := id("session")
	s := &Session{ID: sid, DefaultLabel: "session-" + short(sid, 8), Blocks: make(map[string]*Block)}
	var err error
	s.Label, err = label(a, "label", s.DefaultLabel)
	if err != nil {
		return nil, err
	}
	var inputs []any
	switch v := a["initial_windows"].(type) {
	case nil:
	case []any:
		inputs = v
	case []obj:
		for _, o := range v {
			inputs = append(inputs, o)
		}
	default:
		return nil, invalid("expected initial_windows array")
	}
	if over(m.MaxWindows, len(inputs)) {
		return nil, conflict("window limit reached")
	}
	result := obj{"session_id": sid}
	var windows []obj
	for _, input := range inputs {
		out, e := m.add("", s, "session.new_window", object(input), true)
		if e != nil {
			for _, b := range s.Blocks {
				m.release(b)
			}
			return nil, e
		}
		s.Revision++
		out["revision"] = s.Revision
		windows = append(windows, out)
	}
	if len(windows) > 0 {
		result["initial_windows"] = windows
	}
	m.Sessions = append(m.Sessions, s)
	m.emit("", "session_created", obj{"session": s.Summary()})
	return result, nil
}

func (m *Model) release(b *Block) {
	if m.Close != nil {
		m.Close(b)
	}
}

// build parses a whole subtree before any processes are started. The flattened
// lists also give the API its required preorder for the response.
type build struct {
	sid, host string
	blocks    []*Block
	splits    []string
}

func (p *build) parse(layout obj, depth int) (*Node, error) {
	if depth > 256 {
		return nil, invalid("layout nesting limit reached")
	}
	b, splitInfo := object(layout["block"]), object(layout["split"])
	if (b == nil) == (splitInfo == nil) {
		return nil, invalid("expected exactly one of block or split")
	}
	if b != nil {
		block, e := newBlock(p.sid, p.host, b)
		if e != nil {
			return nil, e
		}
		p.blocks = append(p.blocks, block)
		return &Node{ID: block.ID}, nil
	}
	n, e := split(splitInfo, false)
	if e != nil {
		return nil, e
	}
	p.splits = append(p.splits, n.ID)
	if n.Before, e = p.parse(object(splitInfo["before"]), depth+1); e != nil {
		return nil, e
	}
	if n.After, e = p.parse(object(splitInfo["after"]), depth+1); e != nil {
		return nil, e
	}
	return n, nil
}

func (m *Model) blockCount() int {
	count := 0
	for _, s := range m.Sessions {
		count += len(s.Blocks)
	}
	for _, h := range m.closed {
		count += len(h.blocks)
	}
	return count
}

func (m *Model) add(client string, s *Session, method string, a obj, initial bool) (obj, error) {
	wid := str(a, "window_id")
	w := s.Window(wid)
	var l *Layer
	var anchor, divider *Node
	var err error
	result := obj{}
	layout := object(a["layout"])
	switch method {
	case "session.new_window":
		if over(m.MaxWindows, len(s.Windows)+1) {
			return nil, conflict("window limit reached")
		}
		wid = id("window")
		name, e := label(a, "window_label", "Window "+short(wid, 8))
		if e != nil {
			return nil, e
		}
		w = &Window{ID: wid, Label: name}
		l = &Layer{ID: id("layer"), Kind: "tiled", Bounds: Rect{0, 0, 1, 1}}
		result["window_id"] = wid
	case "session.new_block":
		w = nil
		layout = obj{"block": a}
	case "session.new_layer":
		if wid == "" && w == nil {
			return nil, conflict("There is no active window for the new layer")
		}
		if w == nil {
			return nil, missing("window")
		}
		r, e := bounds(a["bounds"])
		if e != nil {
			return nil, e
		}
		l = &Layer{ID: id("layer"), Kind: "floating", Bounds: r}
		result["layer_id"] = l.ID
	case "session.new_split":
		aid := str(a, "anchor_id")
		if aid == "" && wid == "" && w == nil {
			return nil, conflict("There is no active window to split")
		}
		if aid != "" && wid != "" {
			return nil, invalid("send only one of anchor_id or window_id")
		}
		if aid == "" && w != nil {
			aid = w.Focused
		}
		w, l = s.find(aid)
		if l == nil {
			return nil, missing("anchor")
		}
		anchor = l.Root.find(aid)
		if divider, err = split(a, true); err != nil {
			return nil, err
		}
		result["anchor_id"] = aid
	}
	p := build{sid: s.ID, host: m.HostID}
	tree, err := p.parse(layout, 0)
	if err != nil {
		return nil, err
	}
	n := len(p.blocks) + m.blockCount()
	if initial {
		n += len(s.Blocks)
	}
	if over(m.MaxBlocks, n) {
		return nil, conflict("block limit reached")
	}
	if w != nil && over(m.MaxPanes, len(w.blocks())+len(p.blocks)) {
		return nil, conflict("pane limit reached")
	}
	for i, b := range p.blocks {
		if m.Start != nil {
			if err = m.Start(b); err != nil {
				for _, prev := range p.blocks[:i] {
					m.release(prev)
				}
				return nil, err
			}
		}
	}
	ids := tree.blocks()
	for _, b := range p.blocks {
		s.Blocks[b.ID] = b
		if !initial {
			m.emit(s.ID, "block_created", obj{"block_id": b.ID})
			if client != "" && (m.Attached == nil || m.Attached(client, s.ID)) {
				m.assign(b, client, "create")
			}
		}
	}
	if method == "session.new_block" {
		return obj{"block_id": tree.ID}, nil
	}
	result["block_ids"] = ids
	if anchor != nil {
		anchor.insert(divider, tree, str(a, "side"))
		result["split_ids"] = append([]string{divider.ID}, p.splits...)
	} else {
		l.Root = tree
		l.Focused = ids[0]
		w.Layers = append(w.Layers, l)
		if method == "session.new_window" {
			w.Focused = ids[0]
			s.Windows = append(s.Windows, w)
			if !initial {
				m.emit(s.ID, "window_created", obj{"window_id": w.ID, "label": w.Label})
			}
		}
	}
	if initial || s.Active == "" || flag(a, "focus", method == "session.new_window") {
		s.focus(w, l, ids[0])
	}
	return result, nil
}

func reorder[T comparable](items []T, move, before T) bool {
	from, to := slices.Index(items, move), slices.Index(items, before)
	if from < 0 {
		return false
	}
	if to < 0 {
		to = len(items)
	}
	if to > from {
		to--
	}
	if from == to {
		return false
	}
	if from < to {
		copy(items[from:to], items[from+1:to+1])
	} else {
		copy(items[to+1:from+1], items[to:from])
	}
	items[to] = move
	return true
}
