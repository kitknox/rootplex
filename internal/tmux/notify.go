//go:build tmux

package tmux

import (
	"maps"
	"slices"
)

// Other sessions contribute window names and focus changes to the control
// stream. Pane data and layouts belong only to the attached session.
type otherWindow struct {
	name    string
	session int
	pane    int
	current bool
}

func (c *controller) otherSessions() error {
	next := make(map[int]otherWindow)
	for _, s := range c.bridge.sessions {
		if previous, ok := c.sessions[s.ID]; ok && previous != s.Name {
			if err := c.line("%%session-renamed $%d %s", s.ID, controlText(s.Name)); err != nil {
				return err
			}
		}
		if s.ID == c.current.ID {
			continue
		}
		for _, w := range s.Windows {
			pane := -1
			if w.Active != nil {
				pane = w.Active.ID
			}
			next[w.ID] = otherWindow{name: w.Name, session: s.ID, pane: pane, current: w == s.Active}
		}
	}

	// A client's switch changes which windows it observes, without linking
	// or unlinking any of those windows on the server.
	before := c.unlinked
	c.unlinked = next
	if before == nil {
		return nil
	}
	for _, id := range slices.Sorted(maps.Keys(before)) {
		if w, ok := next[id]; !ok || w.session != before[id].session {
			if err := c.line("%%unlinked-window-close @%d", id); err != nil {
				return err
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(next)) {
		w := next[id]
		old, exists := before[id]
		added := !exists || w.session != old.session
		if added {
			if err := c.line("%%unlinked-window-add @%d", id); err != nil {
				return err
			}
		} else {
			if old.name != w.name {
				if err := c.line("%%unlinked-window-renamed @%d %s", id, controlText(w.name)); err != nil {
					return err
				}
			}
			if w.pane >= 0 && old.pane != w.pane {
				if err := c.line("%%window-pane-changed @%d %%%d", id, w.pane); err != nil {
					return err
				}
			}
		}
		if w.current && (added || !old.current) {
			if err := c.line("%%session-window-changed $%d @%d", w.session, id); err != nil {
				return err
			}
		}
	}
	return nil
}
