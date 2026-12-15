//go:build tmux

package tmux

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kitknox/rootplex/internal/tui"
)

// Registrations are copied while holding the gateway lock. A caller must
// never inspect another client's mutable view or execute its commands.
type registration struct {
	session, previous, name, tty  string
	identity, flags               string
	pid, width, height            int
	control, readOnly, ignoreSize bool
	cancel                        context.CancelFunc
	order                         uint64
	activity, created             int64
	resizes                       map[string][2]int
}

// resize-window issued by a separate CLI process needs to reach the
// connected owner. A refresh-client request belongs to its caller alone.
func (b *bridge) forwardResize(w *Window, cols, rows int) {
	g := b.gateway
	if g == nil || b.current == w.Session {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var target *bridge
	for peer, c := range g.clients {
		if c.session != w.Session.Key || !c.control || c.readOnly || c.ignoreSize {
			continue
		}
		if w.Active != nil && c.identity != "" && w.Active.owner == c.identity {
			target = peer
			break
		}
		if target == nil || c.order > g.clients[target].order {
			target = peer
		}
	}
	if target == nil {
		return
	}
	c := g.clients[target]
	if c.resizes == nil {
		c.resizes = make(map[string][2]int)
	}
	c.resizes[w.Key] = [2]int{cols, rows}
	g.clients[target] = c
	select {
	case target.refreshView <- struct{}{}:
	default:
	}
}

func (b *bridge) applyResizes() {
	if !b.control {
		return
	}
	g := b.gateway
	g.mu.Lock()
	c := g.clients[b]
	pending := c.resizes
	if pending != nil {
		c.resizes = nil
		g.clients[b] = c
	}
	g.mu.Unlock()
	if b.canSize() {
		for key, size := range pending {
			b.rememberSize(key, size[0], size[1])
		}
	}
}

func (b *bridge) register() { b.registerSession(b.current.Key) }

func (c *Client) name() string {
	return cmp.Or(c.TTYName, "client-"+strconv.Itoa(c.PID))
}

func (b *bridge) setClientFields(s *Session, c registration) {
	s.Fields["client_name"] = b.tty
	s.Fields["client_tty"] = b.client.TTYName
	s.Fields["client_readonly"] = formatBool(b.readOnly)
	s.Fields["client_pid"] = strconv.Itoa(b.client.PID)
	s.Fields["client_control_mode"] = formatBool(b.control)
	if c.created != 0 {
		s.Fields["client_created"] = strconv.FormatInt(c.created, 10)
		s.Fields["client_activity"] = strconv.FormatInt(c.activity, 10)
	}
}

func (b *bridge) registerSession(key string) {
	g := b.gateway
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.clients == nil {
		g.clients = make(map[*bridge]registration)
	}
	c, exists := g.clients[b]
	if !exists {
		c.pid, c.tty = b.client.PID, b.client.TTYName
		c.name = b.client.name()
		c.created = time.Now().Unix()
		c.control, c.cancel = b.control, b.cancel
		b.tty = c.name
	}
	flags := b.clientFlags()
	changed := !exists || c.session != key || c.flags != flags || c.width != b.width || c.height != b.height
	if c.session != key {
		c.previous, c.session = c.session, key
		c.resizes = nil
	}
	c.flags = flags
	c.ignoreSize = b.options["ignore-size"] == "1"
	c.width, c.height, c.readOnly = b.width, b.height, b.readOnly
	g.sequence++
	c.order, c.activity = g.sequence, time.Now().Unix()
	g.clients[b] = c
	for _, s := range b.sessions {
		b.setClientFields(s, c)
	}
	if changed {
		g.changedLocked(b)
	}
}

func (b *bridge) touch() {
	g := b.gateway
	g.mu.Lock()
	defer g.mu.Unlock()
	if c, ok := g.clients[b]; ok {
		g.sequence++
		c.order, c.activity = g.sequence, time.Now().Unix()
		g.clients[b] = c
		if b.control {
			for _, s := range b.sessions {
				s.Fields["client_activity"] = strconv.FormatInt(c.activity, 10)
			}
		}
	}
}

func (b *bridge) unregister() {
	g := b.gateway
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, registered := g.clients[b]; registered {
		delete(g.clients, b)
		g.changedLocked(b)
	}
}

func (g *Gateway) changed(origin *bridge) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.changedLocked(origin)
}

func (g *Gateway) changedLocked(origin *bridge) {
	for other, c := range g.clients {
		if other != origin && c.control {
			select {
			case other.refreshView <- struct{}{}:
			default:
			}
		}
	}
}

func (b *bridge) clients() []M {
	g := b.gateway
	g.mu.Lock()
	defer g.mu.Unlock()
	result := make([]M, 0, len(g.clients))
	for other, c := range g.clients {
		if !c.control && other.client.Input != nil {
			size, err := unix.IoctlGetWinsize(int(other.client.Input.Fd()), unix.TIOCGWINSZ)
			if err == nil && size.Col > 0 && size.Row > 0 {
				c.width, c.height = int(size.Col), int(size.Row)
			}
		}
		result = append(result, M{
			"name": c.name, "tty": c.tty, "pid": c.pid, "session_id": c.session,
			"width": c.width, "height": c.height, "control": c.control, "read_only": c.readOnly,
			"created": c.created, "activity": c.activity, "flags": c.flags,
		})
	}
	slices.SortFunc(result, func(a, z M) int { return cmp.Compare(modelText(a, "name"), modelText(z, "name")) })
	return result
}

func (b *bridge) hostSession() string {
	if b.client != nil {
		if id := modelText(b.client.Host, "block_id"); id != "" {
			if p := b.paneByKey(id); p != nil {
				return p.Window.Session.Key
			}
		}
		if s := b.sessionByKey(modelText(b.client.Host, "session_id")); s != nil {
			return s.Key
		}
	}
	return ""
}

// Resolve the command's client, not its session. A short terminal name and
// a single trailing colon are valid client targets. A missing explicit
// target must never fall back to an unrelated connection.
func (b *bridge) targetLocked(name string) *bridge {
	clients := b.gateway.clients
	host := ""
	if name == "" {
		if _, ok := clients[b]; ok {
			return b
		}
		host = b.hostSession()
	} else {
		name = strings.TrimSuffix(name, ":")
		if name == "" {
			return nil
		}
	}
	var target *bridge
	var best registration
	for peer, c := range clients {
		if name != "" && c.name != name && strings.TrimPrefix(c.tty, "/dev/") != name {
			continue
		}
		if target != nil && host != "" && (c.session == host) != (best.session == host) {
			if best.session == host {
				continue
			}
		} else if c.order <= best.order && target != nil {
			continue
		}
		target, best = peer, c
	}
	return target
}

func (b *bridge) selectedClientSession(name string) string {
	if name == "" && b.current == nil {
		if sid := b.hostSession(); sid != "" {
			return sid
		}
	}
	if b.gateway == nil {
		return ""
	}
	b.gateway.mu.Lock()
	defer b.gateway.mu.Unlock()
	return b.gateway.clients[b.targetLocked(name)].session
}

func (b *bridge) selectedClientPrevious(name string) string {
	if b.gateway == nil {
		return ""
	}
	b.gateway.mu.Lock()
	defer b.gateway.mu.Unlock()
	return b.gateway.clients[b.targetLocked(name)].previous
}

func (b *bridge) detach(c command) error {
	if c.has('P') || c.has('E') {
		return errors.New("detach supports leaving the client without launching a command or signaling its parent")
	}
	if !c.has('s') && !c.has('t') && !c.has('a') && b.current != nil {
		b.detached = true
		return nil
	}
	if c.has('s') {
		if b.readOnly {
			return errors.New("a read-only client cannot detach a session")
		}
		if c.get('s') == "" {
			return errors.New("specify a session to detach")
		}
		s, err := b.findSession(c.get('s'))
		if err != nil {
			return err
		}
		return b.detachOthers(s.Key, false)
	}
	g := b.gateway
	if g == nil {
		return errors.New("no attached client")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if c.has('t') && c.get('t') == "" {
		return errors.New("specify a client to detach")
	}
	target := b.targetLocked(c.get('t'))
	if target == nil {
		return errors.New("no matching client on this listener")
	}
	if b.readOnly && (target != b || c.has('a')) {
		return errors.New("a read-only client can only detach itself")
	}
	for peer, registration := range g.clients {
		if (peer == target) != c.has('a') {
			b.disconnect(peer, registration)
		}
	}
	return nil
}

func (b *bridge) disconnect(peer *bridge, c registration) {
	if peer == b {
		b.detached = true
	} else {
		c.cancel()
	}
}

// attach -d and detach -s operate only on the selected session.
func (b *bridge) detachOthers(session string, keepSelf bool) error {
	g := b.gateway
	g.mu.Lock()
	defer g.mu.Unlock()
	for peer, c := range g.clients {
		if c.session == session && (!keepSelf || peer != b) {
			b.disconnect(peer, c)
		}
	}
	return nil
}

func (b *bridge) switchPeer(name, session string) error {
	if b.readOnly {
		return errors.New("a read-only connection cannot switch another client")
	}
	g := b.gateway
	g.mu.Lock()
	target := b.targetLocked(name)
	g.mu.Unlock()
	if target == nil {
		return errors.New("no matching client on this listener")
	}
	if target == b {
		return b.attach(b.sessionByKey(session))
	}
	ctx, cancel := context.WithTimeout(b.ctx, g.Timeout)
	defer cancel()
	done := make(chan error, 1)
	select {
	case <-target.ctx.Done():
		return errors.New("target client detached")
	case <-ctx.Done():
		return ctx.Err()
	case target.switches <- tui.SessionChange{ID: session, Result: done}:
	}
	select {
	case <-target.ctx.Done():
		return errors.New("target client detached")
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		return err
	}
}
