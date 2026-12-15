//go:build tmux

package tmux

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/kitknox/rootplex/internal/wire"
)

func (b *bridge) execute(argv []string) (string, error) {
	c, err := parseCommand(argv)
	if err != nil {
		return "", err
	}
	if c.name == "unlink-window" {
		if !c.has('k') {
			return "", errors.New("window has only one link")
		}
		c.name = "kill-window"
	}
	if b.state == nil {
		b.state = &commandState{}
	}
	if b.options == nil {
		b.options = make(map[string]string)
	}
	if b.subscriptions == nil {
		b.subscriptions = make(map[string]string)
	}
	switch c.name {
	case "capture-pane", "display-message", "list-windows", "list-panes", "list-sessions", "list-clients",
		"show-options", "show-window-options", "has-session":
	default:
		clear(b.captureCache)
	}
	previous := b.sessions
	out, err := b.dispatch(c)
	if err != nil || b.detached || b.readOnly {
		return out, err
	}
	switch c.name {
	case "new-session", "new-window", "new-pane", "split-window", "move-window", "move-pane",
		"join-pane", "swap-pane", "break-pane", "resize-pane", "resize-window", "select-layout",
		"kill-pane", "kill-window":
		if b.changed {
			if err := b.reload(); err != nil {
				return "", err
			}
		}
		err = b.resizeDetached(previous)
	}
	return out, err
}

// Attached clients resize when synchronizing their streams. A one-shot
// command can also create and reshape panes with no viewer attached.
// Request only changed sizes, leaving any existing owner's claims alone.
func (b *bridge) resizeDetached(previous []*Session) error {
	seen := make(map[string][2]int)
	for _, s := range previous {
		for _, w := range s.Windows {
			for _, p := range w.Panes {
				seen[p.Key] = [2]int{p.Width, p.Height}
			}
		}
	}
	for _, s := range b.sessions {
		for _, w := range s.Windows {
			if s == b.current && (b.requested(w) || !b.canSize()) {
				continue
			}
			for _, p := range w.Panes {
				if seen[p.Key] == [2]int{p.Width, p.Height} {
					continue
				}
				if _, err := b.paneCall(p, "resize", M{"columns": p.Width, "rows": p.Height}); err != nil {
					return fmt.Errorf("cannot resize pane %%%d: %w", p.ID, err)
				}
			}
		}
	}
	return nil
}

func (b *bridge) dispatch(c command) (string, error) {
	switch c.name {
	case "list-commands":
		var out strings.Builder
		for _, name := range slices.Sorted(maps.Keys(commandFlags)) {
			canonical, _, _ := strings.Cut(name, " ")
			out.WriteString(canonical + "\n")
		}
		return out.String(), nil
	case "list-keys":
		return listKeys(c), nil
	case "list-sessions", "list-windows", "list-panes", "list-clients", "display-message":
		return b.list(c)
	case "show-options", "show-window-options":
		return b.optionCommand(c)
	case "has-session":
		_, err := b.resolve(c.get('t'), sessionTarget)
		return "", err
	case "refresh-client":
		return "", b.refresh(c)
	case "capture-pane":
		if b.readOnly && !c.has('p') {
			return "", errors.New("read-only client cannot change buffers")
		}
		return b.capture(c)
	case "list-buffers", "show-buffer":
		return b.bufferCommand(c)
	case "detach-client":
		return "", b.detach(c)
	case "attach-session", "switch-client":
		return "", b.connectSession(c)
	case "copy-mode":
		if c.has('q') {
			return "", nil
		}
	}
	if b.readOnly {
		return "", errors.New("command requires a writable client")
	}
	switch c.name {
	case "new-session", "new-window", "new-pane", "split-window":
		return b.create(c)
	case "set-option", "set-window-option":
		return b.optionCommand(c)
	case "set-buffer", "paste-buffer", "delete-buffer":
		return b.bufferCommand(c)
	case "send-keys", "send-prefix", "clear-history":
		t, err := b.resolve(c.get('t'), paneTarget)
		if err != nil {
			return "", err
		}
		if c.name == "clear-history" {
			_, err = b.paneCall(t.p, "clear", M{})
			return "", err
		}
		return "", b.sendKeys(c, t)
	case "select-window", "next-window", "previous-window", "last-window", "select-pane", "last-pane":
		return "", b.focus(c)
	case "rename-session", "rename-window", "kill-session", "kill-window", "kill-pane":
		return "", b.lifecycle(c)
	case "resize-pane", "resize-window", "select-layout":
		return "", b.changeLayout(c)
	case "move-pane", "join-pane", "swap-pane", "move-window", "swap-window", "break-pane":
		return b.move(c)
	default:
		return "", fmt.Errorf("unsupported command %q", c.name)
	}
}

func (b *bridge) mutate(s *Session, method string, payload M) (M, error) {
	if s != nil {
		payload["session_id"] = s.Key
	}
	out, err := b.call(method, payload)
	if err == nil {
		b.changed = true
	}
	return out, err
}

func (b *bridge) connectSession(c command) error {
	dest := c.get('t')
	if c.name == "switch-client" && (c.has('n') || c.has('p') || c.has('l')) {
		name := c.get('c')
		if name == "" && b.current != nil {
			name = b.tty
		}
		var next *Session
		if c.has('l') {
			next = b.sessionByKey(b.selectedClientPrevious(name))
		} else if len(b.sessions) > 1 {
			current := b.sessionByKey(b.selectedClientSession(name))
			if current != nil {
				sessions := slices.Clone(b.sessions)
				slices.SortStableFunc(sessions, func(a, b *Session) int { return strings.Compare(a.Name, b.Name) })
				i := slices.Index(sessions, current)
				delta := 1
				if c.has('p') {
					delta = -1
				}
				next = sessions[(i+len(sessions)+delta)%len(sessions)]
			}
		}
		if next == nil {
			return errors.New("no matching session for this client")
		}
		dest = "$" + strconv.Itoa(next.ID)
	}
	t, err := b.resolve(dest, sessionTarget)
	if err != nil {
		return err
	}
	if c.name == "switch-client" && (b.current == nil || c.has('c') && c.get('c') != b.tty) {
		if err := b.switchPeer(c.get('c'), t.s.Key); err != nil {
			return err
		}
		return b.focusAttachment(t)
	}
	if err := b.checkAttach(t.s); err != nil {
		return err
	}
	if b.client != nil {
		if err := b.client.checkTTY(); err != nil {
			return err
		}
	}
	if err := b.setClientFlags(c.flags['f']); err != nil {
		return err
	}
	if c.has('d') {
		if b.readOnly {
			return errors.New("read-only client cannot detach others")
		}
		if err := b.detachOthers(t.s.Key, true); err != nil {
			return err
		}
	}
	if c.has('r') {
		b.readOnly = true
	}
	if err := b.attach(t.s); err != nil {
		return err
	}
	return b.focusAttachment(t)
}

func (b *bridge) focusAttachment(t target) error {
	if !b.readOnly && t.p != nil && (t.w != t.s.Active || t.p != t.w.Active) {
		_, err := b.mutate(t.s, "session.focus_block", M{"block_id": t.p.Key})
		return err
	}
	return nil
}

func (b *bridge) clientTarget(t target, client M) target {
	s := b.sessionByKey(modelText(client, "session_id"))
	if t.s == nil {
		t = targetSession(s)
	}
	if t.s == nil {
		return t
	}
	cloned := *t.s
	cloned.Fields = maps.Clone(t.s.Fields)
	for _, key := range []string{"name", "tty", "pid", "width", "height", "control", "read_only", "created", "activity", "flags"} {
		value := client[key]
		if flag, ok := value.(bool); ok {
			value = formatBool(flag)
		}
		cloned.Fields["client_"+key] = fmt.Sprint(value)
	}
	if s != nil {
		cloned.Fields["client_session"] = s.Name
	}
	cloned.Fields["client_control_mode"] = cloned.Fields["client_control"]
	cloned.Fields["client_readonly"] = cloned.Fields["client_read_only"]
	t.s = &cloned
	return t
}

func (b *bridge) list(c command) (string, error) {
	template := c.get('F')
	filter := c.get('f')
	var lines []string
	add := func(t target, def string) {
		expr := template
		if !c.has('F') {
			expr = def
		}
		if t.p != nil {
			b.enrich(t.p, expr+filter)
		}
		if filter != "" {
			if v := t.expand(filter); v == "0" || v == "" {
				return
			}
		}
		lines = append(lines, t.expand(expr))
	}
	switch c.name {
	case "display-message":
		var t target
		var err error
		if c.has('t') || !c.has('c') {
			t, err = b.resolve(c.get('t'), paneTarget)
			if err != nil && (len(b.sessions) != 0 || c.has('t')) {
				return "", err
			}
		}
		if c.has('c') {
			name := strings.TrimSuffix(c.get('c'), ":")
			var found M
			for _, client := range b.clients() {
				if name != "" && (name == modelText(client, "name") || name == strings.TrimPrefix(modelText(client, "tty"), "/dev/")) {
					found = client
					break
				}
			}
			if found == nil {
				return "", fmt.Errorf("unknown client %q", name)
			}
			t = b.clientTarget(t, found)
		}
		if c.has('l') {
			return c.arg(0) + "\n", nil
		}
		if len(c.args) > 1 || len(c.args) > 0 && c.has('F') {
			return "", errors.New("expected one display format")
		}
		add(t, cmp.Or(c.arg(0), "[#{session_name}] #{window_index}:#{window_name}.#{pane_index}"))
	case "list-sessions":
		for _, s := range b.sessions {
			add(targetSession(s), "#{session_name}: #{session_windows} windows#{?session_attached, (attached),}")
		}
	case "list-clients":
		limit := ""
		if c.has('t') {
			s, err := b.findSession(c.get('t'))
			if err != nil {
				return "", err
			}
			limit = s.Key
		}
		for _, client := range b.clients() {
			s := b.sessionByKey(modelText(client, "session_id"))
			if s == nil || limit != "" && s.Key != limit {
				continue
			}
			add(b.clientTarget(targetSession(s), client), "#{client_name}: #{session_name} [#{client_width}x#{client_height}]")
		}
	case "list-windows", "list-panes":
		sessions := b.sessions
		var only *Window
		if !c.has('a') {
			kind := sessionTarget
			if c.name == "list-panes" && !c.has('s') {
				kind = windowTarget
			}
			t, err := b.resolve(c.get('t'), kind)
			if err != nil {
				return "", err
			}
			if kind == windowTarget {
				only = t.w
			}
			sessions = []*Session{t.s}
		}
		prefix := ""
		if c.has('a') {
			prefix = "#{session_name}:"
		}
		for _, s := range sessions {
			for _, w := range s.Windows {
				if only != nil && only != w {
					continue
				}
				if c.name == "list-windows" {
					add(targetWindow(w), prefix+"#{window_index}: #{window_name}#{window_flags} (#{window_panes} panes) [#{window_width}x#{window_height}] [layout #{window_layout}] #{window_id}#{?window_active, (active),}")
				} else {
					prefixPane := prefix
					if only == nil {
						prefixPane += "#{window_index}."
					}
					for _, p := range w.Panes {
						add(targetPane(p), prefixPane+"#{pane_index}: [#{pane_width}x#{pane_height}] [history #{history_size}/#{history_limit}] #{pane_id}#{?pane_active, (active),}")
					}
				}
			}
		}
	}
	if len(lines) == 0 {
		return "", nil
	}
	if c.has('r') {
		slices.Reverse(lines)
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func (b *bridge) create(c command) (string, error) {
	var s *Session
	var t target
	var err error
	if c.name == "new-session" {
		if c.has('t') {
			return "", errors.New("grouped sessions are unavailable")
		}
		if c.has('s') && b.exactSession(c.get('s')) != nil || !c.has('s') && c.has('A') && b.defaultSession() != nil {
			if !c.has('A') {
				return "", fmt.Errorf("session %q already exists", c.get('s'))
			}
			c.flags['t'] = c.flags['s']
			if c.has('D') {
				c.flags['d'] = []string{"1"}
			} else {
				delete(c.flags, 'd')
			}
			return "", b.connectSession(c)
		}
		if !c.has('d') && b.client != nil {
			if err := b.client.checkTTY(); err != nil {
				return "", err
			}
		}
	} else {
		if c.name == "new-window" {
			t, err = b.destination(c, nil)
		} else {
			t, err = b.resolve(c.get('t'), paneTarget)
		}
		if err != nil {
			return "", err
		}
		s = t.s
	}
	opts := M{}
	dir := cmp.Or(c.get('c'), b.cwd)
	if strings.Contains(dir, "#") && t.p != nil {
		b.enrich(t.p, dir)
		dir = t.expand(dir)
	}
	if dir != "" {
		opts["cwd"] = dir
	}
	if len(c.args) > 0 {
		opts["shell"] = "none"
		if len(c.args) == 1 {
			opts["command"] = []string{"/bin/sh", "-c", c.args[0]}
		} else {
			opts["command"] = c.args
		}
	}
	if c.has('e') {
		env := M{}
		for _, e := range c.flags['e'] {
			name, value, ok := strings.Cut(e, "=")
			if !ok || name == "" {
				return "", fmt.Errorf("expected NAME=value for -e")
			}
			env[name] = value
		}
		opts["env"] = env
	}
	block := M{"flavor": wire.Terminal + ".shell", "options": opts}
	payload := M{"layout": M{"block": block}}
	if c.has('n') {
		payload["window_label"] = c.get('n')
	}
	method := "session.new_window"
	x, y := b.dimensions("")
	switch c.name {
	case "new-session":
		method = "session.create"
		name := c.get('s')
		if name == "" {
			for n := 0; ; n++ {
				name = strconv.Itoa(n)
				if b.exactSession(name) == nil {
					break
				}
			}
		}
		if c.has('x') {
			x, _ = strconv.Atoi(c.get('x'))
		}
		if c.has('y') {
			y, _ = strconv.Atoi(c.get('y'))
		}
		if !validSize(x, y) {
			return "", errors.New("invalid session dimensions")
		}
		payload = M{"label": name, "initial_windows": []M{payload}}
	case "split-window":
		method = "session.new_split"
		payload["anchor_id"] = t.p.Key
		if err := splitSettings(payload, c, t.p); err != nil {
			return "", err
		}
	case "new-pane":
		bounds, err := newLayerBounds(c, t)
		if err != nil {
			return "", err
		}
		method = "session.new_layer"
		payload["window_id"] = t.w.Key
		payload["bounds"] = bounds
	}
	if s != nil {
		payload["focus"] = !c.has('d')
	}
	keepZoom := c.has('Z') && t.w != nil && t.w.Zoomed
	out, err := b.mutate(s, method, payload)
	if err != nil {
		return "", err
	}
	if c.name == "new-session" {
		b.rememberSize(modelText(out, "session_id"), x, y)
	} else if (c.name == "split-window" || c.name == "new-pane") && !c.has('d') {
		if err := b.restoreActiveWindow(t); err != nil {
			return "", err
		}
	} else if c.name == "new-window" && (c.has('a') || c.has('b')) && t.w != nil {
		if err := b.positionWindow(s, modelText(out, "window_id"), t.w, c.has('a')); err != nil {
			return "", err
		}
	}
	if err := b.reload(); err != nil {
		return "", err
	}
	if c.name == "new-session" {
		s = b.sessionByKey(modelText(out, "session_id"))
		if s == nil {
			return "", errors.New("created session is no longer available")
		}
		t = targetSession(s)
		if !c.has('d') {
			if err := b.setClientFlags(c.flags['f']); err != nil {
				return "", err
			}
			if err := b.attach(s); err != nil {
				return "", err
			}
		}
	} else {
		key := modelText(out, "block_id")
		if ids, ok := out["block_ids"].([]any); ok && len(ids) > 0 {
			key, _ = ids[0].(string)
		}
		if p := b.paneByKey(key); p != nil {
			t = targetPane(p)
			if keepZoom {
				if _, err := b.mutate(t.s, "session.zoom_block", M{"block_id": p.Key, "zoom": true}); err != nil {
					return "", err
				}
				if err := b.restoreActiveWindow(t); err != nil {
					return "", err
				}
			}
		} else if c.has('P') {
			return "", errors.New("created pane is no longer available")
		}
	}
	if !c.has('P') {
		return "", nil
	}
	def := "#{session_name}:#{window_index}.#{pane_index}"
	if c.name == "new-session" {
		def = "#{session_name}:"
	}
	template := cmp.Or(c.get('F'), def)
	if t.p != nil {
		b.enrich(t.p, template)
	}
	return t.expand(template) + "\n", nil
}
