package layout

import "slices"

// Claims include the current owner. Taking ownership changes priority, but
// preserves others' claims so that a previous owner can take over again.
type claim struct {
	client string
	take   bool
}

func (b *Block) forget(client string) {
	b.claims = slices.DeleteFunc(b.claims, func(c claim) bool { return c.client == client })
	if b.restoreOwner == client {
		b.restoreOwner = ""
	}
}

func (m *Model) candidate(b *Block) string {
	// Claims are appended chronologically. A take outranks all requests.
	fallback := ""
	for i := len(b.claims) - 1; i >= 0; i-- {
		c := b.claims[i]
		if m.lost[c.client] {
			continue
		}
		if c.take {
			return c.client
		}
		if fallback == "" {
			fallback = c.client
		}
	}
	return fallback
}

func (m *Model) assign(b *Block, client, mode string) {
	b.forget(client)
	b.claims = append(b.claims, claim{client, mode != "request"})
	if b.Owner == "" || mode != "request" {
		m.setOwner(b, client, mode)
	}
}

func (m *Model) setOwner(b *Block, owner, reason string) {
	if b.Owner == owner {
		return
	}
	p := obj{"block_id": b.ID, "reason": reason}
	put(p, "previous", b.Owner)
	put(p, "owner", owner)
	b.Owner = owner
	// A change after handoff invalidates the disconnected owner's right to
	// reclaim this particular block, even if the same substitute returns later.
	b.restoreOwner = ""
	if m.Owner != nil {
		m.Owner(b)
	}
	m.emit(b.SessionID, "block_owner_changed", p)
}

func (m *Model) unclaim(b *Block, client, reason string) {
	b.forget(client)
	if b.Owner == client {
		m.setOwner(b, m.candidate(b), reason)
	}
}

func (m *Model) claim(client string, s *Session, method string, a obj) (obj, error) {
	ids, err := list(a["block_ids"])
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		ids = s.ids()
	}
	mode := str(a, "mode")
	if mode == "" {
		mode = "take"
	}
	if mode != "take" && mode != "request" {
		return nil, invalid("Use take or request to claim panes")
	}
	for _, id := range ids {
		if s.Blocks[id] == nil {
			return nil, invalid("Every block_id must belong to this session")
		}
	}
	changed := false
	seen := make(map[string]bool, len(ids))
	out := make([]obj, 0, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		b := s.Blocks[id]
		prev := b.Owner
		if method == "session.disown_block" {
			m.unclaim(b, client, "disown")
		} else {
			m.assign(b, client, mode)
		}
		if prev != b.Owner && s.WindowID(id) != "" {
			changed = true
		}
		r := obj{"block_id": id}
		put(r, "owner", b.Owner)
		out = append(out, r)
	}
	if changed {
		m.changed(s)
	}
	return obj{"blocks": out}, nil
}

// updateOwners coalesces changes to placed blocks into a single view event.
func (m *Model) updateOwners(s *Session, edit func(*Block)) {
	changed := false
	for _, b := range s.Blocks {
		old := b.Owner
		edit(b)
		if b.Owner != old && s.WindowID(b.ID) != "" {
			changed = true
		}
	}
	if changed {
		m.changed(s)
	}
}

// Lost temporarily removes a client from consideration while preserving its
// position in every claim queue during the reconnection interval.
func (m *Model) Lost(client string) {
	if m.lost == nil {
		m.lost = make(map[string]bool)
	}
	m.lost[client] = true
	for _, s := range m.Sessions {
		m.updateOwners(s, func(b *Block) {
			if b.Owner == client {
				m.setOwner(b, m.candidate(b), "lost")
				b.restoreOwner = client
			}
		})
	}
}

func (m *Model) Resume(client string) {
	if !m.lost[client] {
		return
	}
	delete(m.lost, client)
	for _, s := range m.Sessions {
		m.updateOwners(s, func(b *Block) {
			if b.restoreOwner == client {
				m.setOwner(b, client, "restore")
			} else if b.Owner == "" {
				m.setOwner(b, m.candidate(b), "restore")
			}
		})
	}
}

func (m *Model) Detach(client, sid string) {
	if s := m.Session(sid); s != nil {
		m.closed = slices.DeleteFunc(m.closed, func(h closure) bool {
			if h.session != s || h.client != client || h.method == "session.destroy" {
				return false
			}
			m.freeHeld(h)
			return true
		})
		m.updateOwners(s, func(b *Block) { m.unclaim(b, client, "disconnect") })
	}
}

func (m *Model) Disconnect(client string) {
	for _, s := range m.Sessions {
		m.Detach(client, s.ID)
	}
	delete(m.lost, client)
	m.closed = slices.DeleteFunc(m.closed, func(h closure) bool {
		if h.client != client {
			return false
		}
		m.freeHeld(h)
		return true
	})
	if m.Principal == nil {
		delete(m.history, client)
	}
}
