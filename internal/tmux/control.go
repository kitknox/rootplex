//go:build tmux

package tmux

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kitknox/rootplex/internal/wire"
)

// The command loop is the only writer. A notification or a pane packet may
// not split a guarded response, even across a multi-command input line.
type controller struct {
	*bridge
	out      io.Writer
	seq      uint64
	last     *Session
	sessions map[int]string
	unlinked map[int]otherWindow
	buffers  map[string]string
	peers    map[string]string
	values   map[string]string
}

// Turning output on or off does not change a pane's pause state. The
// pending notifications retain the argument order of repeated -A clauses.
type paneFlow struct {
	off, paused bool
}

type flowEvent struct {
	id     int
	action string
}

func (b *bridge) adjustOutput(id int, action string) {
	if b.outputFlags == nil {
		b.outputFlags = make(map[int]paneFlow)
	}
	flow := b.outputFlags[id]
	switch action {
	case "off", "on":
		flow.off = action == "off"
	case "pause", "continue":
		pause := action == "pause"
		if flow.paused != pause {
			b.outputEvents = append(b.outputEvents, flowEvent{id, action})
			flow.paused = pause
		}
	}
	if flow == (paneFlow{}) {
		delete(b.outputFlags, id)
	} else {
		b.outputFlags[id] = flow
	}
}

func (c *controller) flushFlowEvents() error {
	for _, event := range c.outputEvents {
		if err := c.line("%%%s %%%d", event.action, event.id); err != nil {
			return err
		}
	}
	c.outputEvents = nil
	return nil
}

func controlText(value string) string {
	return wire.DisplayLine(value)
}

func (c *controller) line(pattern string, args ...any) error {
	_, err := fmt.Fprintf(c.out, pattern+"\n", args...)
	return err
}

func (c *controller) response(flags int, out string, failure error) error {
	c.seq++
	tag := fmt.Sprintf("%d %d %d", time.Now().Unix(), c.seq, flags)
	if err := c.line("%%begin %s", tag); err != nil {
		return err
	}
	if failure != nil {
		if err := c.line("%s", controlText(failure.Error())); err != nil {
			return err
		}
		return c.line("%%error %s", tag)
	}
	if out != "" {
		if !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
		if _, err := io.WriteString(c.out, out); err != nil {
			return err
		}
	}
	return c.line("%%end %s", tag)
}
func (c *controller) batch(commands [][]string, flags int) error {
	if err := validateBatch(commands); err != nil {
		if e := c.response(flags, "", err); e != nil {
			return e
		}
		if flags == 0 {
			return err
		}
		return nil
	}
	if len(commands) > 1 {
		c.captureCache = make(map[string]captureScreen)
		defer func() { c.captureCache = nil }()
	}
	for _, args := range commands {
		out, err := c.execute(args)
		if err == nil && c.changed {
			err = c.reload()
		}
		if err == nil && !c.detached && c.last != c.current {
			err = c.syncStreams()
		}
		if e := c.response(flags, out, err); e != nil {
			return e
		}
		if e := c.flushFlowEvents(); e != nil {
			return e
		}
		if err != nil {
			if flags == 0 {
				return err
			}
			break
		}
		if c.detached {
			break
		}
		if c.current != c.last || len(c.rearmed) > 0 {
			if err := c.notify(); err != nil {
				return err
			}
		}
		if err := c.notifyBuffers(); err != nil {
			return err
		}
	}
	return nil
}

func (b *bridge) runControl(initial [][]string) (err error) {
	defer func() {
		// External detach closes the backend and interrupts writes. Any
		// of those signals may win the select before the context itself.
		if b.ctx.Err() != nil {
			err = nil
		}
	}()
	if b.client.wire != nil {
		// A detach request can arrive from another client while this
		// one's output pipe is full. Wake the writer as well as the reader.
		stopWrite := context.AfterFunc(b.ctx, func() { b.client.Output.SetWriteDeadline(time.Now()) })
		defer stopWrite()
	}
	c := &controller{bridge: b, out: b.client.Output, values: map[string]string{}}
	if err := c.batch(initial, 0); err != nil {
		return err
	}
	if b.current == nil || b.detached {
		return nil
	}
	lines := make(chan string, 32)
	readErr := make(chan error, 1)
	done := make(chan struct{})
	readerCtx := b.client.ctx
	if b.client.wire == nil {
		// A direct stream may still need to read a final acknowledgement.
		b.client.waitLines = lines
	} else {
		var stopReader context.CancelFunc
		readerCtx, stopReader = context.WithCancel(b.ctx)
		defer func() {
			stopReader()
			if b.client.Input.SetReadDeadline(time.Now()) == nil {
				<-done
			}
		}()
	}
	defer func() {
		b.client.waitExit = b.options["wait-exit"] == "1"
	}()
	go func() {
		defer close(done)
		defer close(readErr)
		scan := bufio.NewScanner(b.client.Input)
		scan.Buffer(make([]byte, 4096), 4<<20)
		defer close(lines)
		for scan.Scan() {
			select {
			case lines <- scan.Text():
			case <-readerCtx.Done():
				return
			}
		}
		readErr <- scan.Err()
	}()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for !b.detached {
		select {
		case <-b.ctx.Done():
			return nil
		case <-b.peer.Done():
			return errors.New("session connection closed")
		case input, ok := <-lines:
			if !ok {
				return <-readErr
			}
			if input == "" {
				return nil
			}
			b.touch()
			// Apply the already queued stream data before the next command.
			// In particular, a continue followed by a capture must account
			// for bytes received while paused, without replaying them.
			for range len(b.output) {
				if err := c.paneOutput(<-b.output); err != nil {
					return err
				}
				if b.detached {
					return nil
				}
			}
			commands, err := parseCommands(input)
			if err != nil {
				if e := c.response(1, "", err); e != nil {
					return e
				}
				continue
			}
			if err = c.batch(commands, 1); err != nil {
				return err
			}
		case <-b.peer.Changed():
			if err := c.update(); err != nil {
				return err
			}
		case <-b.refreshView:
			if err := c.update(); err != nil {
				return err
			}
		case request := <-b.switches:
			err := b.reload()
			if err == nil {
				err = b.attach(b.sessionByKey(request.ID))
			}
			if err == nil {
				err = c.syncStreams()
			}
			request.Result <- err
			if err == nil {
				if err := c.notify(); err != nil {
					return err
				}
			}
		case data := <-b.output:
			if err := c.paneOutput(data); err != nil {
				return err
			}
		case <-tick.C:
			if err := c.notifyBuffers(); err != nil {
				return err
			}
			if err := c.checkSubscriptions(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *controller) update() error {
	if err := c.reload(); err != nil {
		return err
	}
	if c.detached {
		return nil
	}
	if err := c.syncStreams(); err != nil {
		return err
	}
	return c.notify()
}

func escapeOutput(data []byte, asciiOnly bool) string {
	var escaped strings.Builder
	for _, ch := range data {
		if ch < ' ' || ch == '\\' || asciiOnly && ch > '~' {
			escaped.WriteByte('\\')
			escaped.WriteByte('0' + ch>>6)
			escaped.WriteByte('0' + (ch>>3)&7)
			escaped.WriteByte('0' + ch&7)
		} else {
			escaped.WriteByte(ch)
		}
	}
	return escaped.String()
}

func (c *controller) paneOutput(item outputChunk) error {
	f := item.feed
	if c.streams[f.key] != f {
		return nil
	}
	if item.err != nil {
		f.close()
		delete(c.streams, f.key)
		return c.update()
	}
	if item.cols != 0 {
		if err := f.mirror.Resize(item.cols, item.rows); err != nil {
			return err
		}
		// The owner in our last view can already have been superseded.
		if p := c.paneByKey(f.key); p != nil && (item.cols != f.cols || item.rows != f.rows) {
			delete(c.measured, p.Window.Key)
			return c.update()
		}
		return nil
	}
	if _, err := f.mirror.Feed(item.bytes); err != nil {
		return err
	}
	return c.writePaneOutput(f.id, item.bytes, time.Since(item.at))
}

func (c *controller) writePaneOutput(id int, data []byte, delay time.Duration) error {
	flow := c.outputFlags[id]
	if c.options["no-output"] == "1" || flow.off || flow.paused {
		return nil
	}
	if seconds, ok := c.options["pause-after"]; ok {
		n, _ := strconv.Atoi(seconds)
		if delay.Milliseconds() > 0 && delay >= time.Duration(n)*time.Second {
			c.adjustOutput(id, "pause")
			return c.flushFlowEvents()
		}
		return c.line("%%extended-output %%%d %d : %s", id, delay.Milliseconds(), escapeOutput(data, false))
	}
	if delay >= 5*time.Minute {
		return errors.New("control client is five minutes behind pane output")
	}
	return c.line("%%output %%%d %s", id, escapeOutput(data, false))
}

func (c *controller) notify() error {
	s := c.current
	if s == nil {
		return nil
	}
	old := c.last
	c.last = s
	names := map[int]string{}
	for _, session := range c.bridge.sessions {
		names[session.ID] = session.Name
	}
	if old == nil || s.Key != old.Key {
		c.unlinked = nil
		c.values = map[string]string{}
		if err := c.line("%%session-changed $%d %s", s.ID, controlText(s.Name)); err != nil {
			return err
		}
	} else {
		if err := c.windows(old, s); err != nil {
			return err
		}
	}
	if err := c.otherSessions(); err != nil {
		return err
	}
	if c.sessions != nil && !maps.EqualFunc(names, c.sessions, func(_, _ string) bool { return true }) {
		if err := c.line("%%sessions-changed"); err != nil {
			return err
		}
	}
	c.sessions = names
	if err := c.notifyClients(); err != nil {
		return err
	}
	return c.checkSubscriptions()
}

func (c *controller) notifyBuffers() error {
	c.state.mu.Lock()
	if c.buffers != nil && maps.Equal(c.buffers, c.state.buffers) {
		c.state.mu.Unlock()
		return nil
	}
	buffers := make(map[string]string, len(c.state.buffers))
	maps.Copy(buffers, c.state.buffers)
	c.state.mu.Unlock()
	if c.buffers != nil {
		for _, name := range slices.Sorted(maps.Keys(c.buffers)) {
			if _, ok := buffers[name]; !ok {
				if err := c.line("%%paste-buffer-deleted %s", controlText(name)); err != nil {
					return err
				}
			}
		}
		for _, name := range slices.Sorted(maps.Keys(buffers)) {
			if text, ok := c.buffers[name]; !ok || text != buffers[name] {
				if err := c.line("%%paste-buffer-changed %s", controlText(name)); err != nil {
					return err
				}
			}
		}
	}
	c.buffers = buffers
	return nil
}

func (c *controller) notifyClients() error {
	peers := map[string]string{}
	counts := map[string]int{}
	for _, client := range c.clients() {
		name := modelText(client, "name")
		key := modelText(client, "session_id")
		counts[key]++
		if name != c.tty {
			peers[name] = key
		}
	}
	for _, s := range c.bridge.sessions {
		s.Fields["session_attached"] = strconv.Itoa(counts[s.Key])
	}
	if c.peers != nil {
		for _, name := range slices.Sorted(maps.Keys(c.peers)) {
			if _, ok := peers[name]; !ok {
				if err := c.line("%%client-detached %s", controlText(name)); err != nil {
					return err
				}
			}
		}
		for _, name := range slices.Sorted(maps.Keys(peers)) {
			if peers[name] != c.peers[name] {
				if s := c.sessionByKey(peers[name]); s != nil {
					if err := c.line("%%client-session-changed %s $%d %s", controlText(name), s.ID, controlText(s.Name)); err != nil {
						return err
					}
				}
			}
		}
	}
	c.peers = peers
	return nil
}

func (c *controller) windows(old, s *Session) error {
	before := map[int]*Window{}
	for _, w := range old.Windows {
		before[w.ID] = w
	}
	for _, w := range s.Windows {
		prev := before[w.ID]
		delete(before, w.ID)
		if prev == nil {
			if err := c.line("%%window-add @%d", w.ID); err != nil {
				return err
			}
			continue
		}
		if prev.Name != w.Name {
			if err := c.line("%%window-renamed @%d %s", w.ID, controlText(w.Name)); err != nil {
				return err
			}
		}
		if w.Active != nil && (prev.Active == nil || w.Active.ID != prev.Active.ID) {
			if err := c.line("%%window-pane-changed @%d %%%d", w.ID, w.Active.ID); err != nil {
				return err
			}
		}
		if layout(prev) != layout(w) || visibleLayout(prev) != visibleLayout(w) {
			if err := c.line("%%layout-change @%d %s %s %s", w.ID, layout(w), visibleLayout(w), format("#{window_raw_flags}", s, w, w.Active)); err != nil {
				return err
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(before)) {
		if err := c.line("%%window-close @%d", id); err != nil {
			return err
		}
	}
	if s.Active != nil && (old.Active == nil || s.Active.ID != old.Active.ID) {
		return c.line("%%session-window-changed $%d @%d", s.ID, s.Active.ID)
	}
	return nil
}

func (c *controller) checkSubscriptions() error {
	s := c.current
	if s == nil {
		return nil
	}
	next := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(c.subscriptions)) {
		dest, expr, _ := strings.Cut(c.subscriptions[name], ":")
		check := func(w *Window, p *Pane, scope string) error {
			if p != nil {
				c.enrich(p, expr)
			}
			key := fmt.Sprintf("%s $%d %s", controlText(name), s.ID, scope)
			value := controlText(format(expr, s, w, p))
			next[key] = value
			if previous, ok := c.values[key]; ok && value == previous && !c.rearmed[name] {
				return nil
			}
			return c.line("%%subscription-changed %s : %s", key, value)
		}
		if dest == "" || strings.HasPrefix(dest, "$") {
			t := targetSession(s)
			if err := check(t.w, t.p, "- - -"); err != nil {
				return err
			}
			continue
		}
		for _, w := range s.Windows {
			id := "@" + strconv.Itoa(w.ID)
			scope := id + " " + strconv.Itoa(w.Index) + " "
			if dest == "@*" || dest == id {
				if err := check(w, w.Active, scope+"-"); err != nil {
					return err
				}
			} else if strings.HasPrefix(dest, "%") {
				for _, p := range w.Panes {
					pane := "%" + strconv.Itoa(p.ID)
					if dest == "%*" || dest == pane {
						if err := check(w, p, scope+pane); err != nil {
							return err
						}
					}
				}
			}
		}
	}
	c.values = next
	clear(c.rearmed)
	return nil
}
