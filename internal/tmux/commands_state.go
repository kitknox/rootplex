//go:build tmux

package tmux

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// One commandState is shared by all connections on a listener. Keys for
// session, window and pane settings are immutable backend identifiers.
type commandState struct {
	mu          sync.Mutex
	fields      map[string]map[string]string
	colors      map[string]M
	focus       map[string]selection
	buffers     map[string]string
	bufferOrder []string
	nextBuffer  uint64
}

// Last-window and last-pane follow focus changes, independent of the
// order in which windows were created or subsequently rearranged.
type selection struct{ active, last string }

func (s *commandState) previous(parent, current string) string {
	if s.focus == nil {
		s.focus = make(map[string]selection)
	}
	v := s.focus[parent]
	if v.active != current {
		v.active, v.last = current, v.active
		s.focus[parent] = v
	}
	return v.last
}

func (b *bridge) dimensions(key string) (int, int) {
	if size, ok := b.sizes[key]; ok && b.canSize() {
		return size[0], size[1]
	}
	x, y := b.width, b.height
	if x <= 0 {
		x = 80
	}
	if y <= 0 {
		y = 24
	}
	return x, y
}

func (b *bridge) rememberSize(key string, x, y int) {
	if b.sizes == nil {
		b.sizes = make(map[string][2]int)
		b.take = make(map[string]bool)
	}
	b.sizes[key] = [2]int{x, y}
	b.take[key] = true
}

func (b *bridge) clientFlags() string {
	var clientFlags []string
	if b.control {
		clientFlags = append(clientFlags, "control-mode")
	}
	if b.readOnly {
		clientFlags = append(clientFlags, "read-only")
	}
	for key, value := range b.options {
		if key == "read-only" {
			continue
		} else if key == "pause-after" {
			clientFlags = append(clientFlags, key+"="+value)
		} else if value == "1" {
			clientFlags = append(clientFlags, key)
		}
	}
	slices.Sort(clientFlags)
	return strings.Join(clientFlags, ",")
}

func (b *bridge) applySettings(s *Session) {
	if b.state == nil {
		return
	}
	b.state.mu.Lock()
	defer b.state.mu.Unlock()
	settings := b.state.fields
	apply := func(dst map[string]string, key string) { maps.Copy(dst, settings[key]) }
	apply(s.Fields, "")
	apply(s.Fields, s.Key)
	s.Fields["client_flags"] = b.clientFlags()
	if b.control {
		s.Fields["client_width"] = strconv.Itoa(b.width)
		s.Fields["client_height"] = strconv.Itoa(b.height)
	}
	var lastWindow string
	if s.Active != nil {
		lastWindow = b.state.previous(s.Key, s.Active.Key)
	}
	for _, w := range s.Windows {
		w.Fields["window_last_flag"] = formatBool(w.Key == lastWindow)
		w.NewLayouts = b.options["new-layouts"] == "1"
		apply(w.Fields, w.Key)
		if size, ok := b.sizes[w.Key]; ok && b.sized(w) {
			w.setDimensions(size[0], size[1])
		}
		var lastPane string
		if w.Active != nil {
			lastPane = b.state.previous(w.Key, w.Active.Key)
		}
		for _, p := range w.Panes {
			p.Fields["pane_last"] = formatBool(p.Key == lastPane)
			apply(p.Fields, p.Key)
		}
	}
}

func (b *bridge) setClientFlags(flags []string) error {
	for _, raw := range flags {
		for part := range strings.SplitSeq(raw, ",") {
			if part == "" {
				continue
			}
			if part == "no-output" || part == "!no-output" {
				clear(b.outputFlags)
			}
			if strings.HasPrefix(part, "!") {
				name, _, _ := strings.Cut(part[1:], "=")
				delete(b.options, name)
				continue
			}
			name, value, has := strings.Cut(part, "=")
			if !has {
				value = "1"
			}
			switch name {
			case "pause-after":
				if !has {
					value = "0"
				}
				n, err := strconv.ParseUint(value, 10, 31)
				if err != nil || n > (1<<32-1)/1000 {
					return errors.New("invalid pause interval")
				}
				value = strconv.FormatUint(n, 10)
			case "read-only":
				b.readOnly = true
			}
			b.options[name] = value
		}
	}
	return nil
}

func validSize(x, y int) bool {
	return x > 0 && y > 0 && x <= 65535 && y <= 65535 && x*y <= 4<<20
}

func (b *bridge) refresh(c command) error {
	if err := b.setClientFlags(slices.Concat(c.flags['F'], c.flags['f'])); err != nil {
		return err
	}
	if !b.readOnly {
		for _, report := range c.flags['r'] {
			if err := b.applyColorReport(report); err != nil {
				return err
			}
		}
	}
	var available map[int]bool
	if c.has('A') {
		available = make(map[int]bool)
		for _, s := range b.sessions {
			for _, w := range s.Windows {
				for _, p := range w.Panes {
					available[p.ID] = true
				}
			}
		}
	}
	for _, spec := range c.flags['A'] {
		for _, adjustment := range strings.Fields(strings.ReplaceAll(spec, ",", " ")) {
			raw, action, _ := strings.Cut(adjustment, ":")
			id, err := strconv.Atoi(strings.TrimPrefix(raw, "%"))
			if err != nil || id < 0 || !strings.HasPrefix(raw, "%") {
				return fmt.Errorf("invalid pane id %q", raw)
			}
			switch action {
			case "on", "off", "pause", "continue":
				if available[id] {
					b.adjustOutput(id, action)
				}
			default:
				return fmt.Errorf("invalid output mode %q", action)
			}
		}
	}
	for _, spec := range c.flags['B'] {
		name, subscription, add := strings.Cut(spec, ":")
		if name == "" || add && !strings.Contains(subscription, ":") {
			return errors.New("expected name:target:format")
		}
		if !add {
			delete(b.subscriptions, name)
		} else {
			b.subscriptions[name] = subscription
		}
		if b.rearmed == nil {
			b.rearmed = make(map[string]bool)
		}
		b.rearmed[name] = true
	}
	if c.has('f') || c.has('F') {
		if b.current != nil && b.gateway != nil {
			b.register()
		}
		for _, s := range b.sessions {
			b.applySettings(s)
		}
		b.changed = true
	}
	for _, spec := range c.flags['C'] {
		s := b.defaultSession()
		if s == nil {
			return errors.New("resize requires a session")
		}
		var window *Window
		if dest, size, ok := strings.Cut(spec, ":"); ok {
			t, err := b.resolve(dest, windowTarget)
			if err != nil {
				return err
			}
			window, s, spec = t.w, t.s, size
		}
		if window != nil && spec == "" {
			if !b.readOnly && b.options["ignore-size"] != "1" {
				delete(b.sizes, window.Key)
				delete(b.take, window.Key)
				delete(b.measured, window.Key)
				b.changed = true
				if err := b.resize(b.width, b.height); err != nil {
					return err
				}
			}
			continue
		}
		left, right, _ := strings.Cut(strings.Replace(spec, ",", "x", 1), "x")
		x, _ := strconv.Atoi(left)
		y, _ := strconv.Atoi(right)
		if !validSize(x, y) {
			return errors.New("invalid terminal dimensions")
		}
		if b.readOnly || b.options["ignore-size"] == "1" {
			if window == nil {
				b.width, b.height = x, y
				if b.current != nil && b.gateway != nil {
					b.register()
				}
			}
			continue
		}
		if window != nil {
			b.rememberSize(window.Key, x, y)
			x, y = b.dimensions(s.Key)
		} else {
			b.rememberSize(s.Key, x, y)
		}
		b.changed = true
		if err := b.resize(x, y); err != nil {
			return err
		}
	}
	return nil
}

// Reports are terminal replies, not user input. Accept only the default
// foreground/background OSC replies and translate them to theme values.
func reportedColor(report string) (string, string, bool) {
	osc, ok := strings.CutPrefix(report, "\x1b]")
	if !ok {
		return "", "", false
	}
	if strings.HasSuffix(osc, "\a") {
		osc = strings.TrimSuffix(osc, "\a")
	} else if strings.HasSuffix(osc, "\x1b\\") {
		osc = strings.TrimSuffix(osc, "\x1b\\")
	} else {
		return "", "", false
	}
	param, rgb, ok := strings.Cut(osc, ";rgb:")
	if !ok || param != "10" && param != "11" {
		return "", "", false
	}
	parts := strings.Split(rgb, "/")
	if len(parts) != 3 {
		return "", "", false
	}
	color := "#"
	for _, component := range parts {
		n, err := strconv.ParseUint(component, 16, 16)
		if err != nil || len(component) > 4 {
			return "", "", false
		}
		limit := uint64(1)<<(4*len(component)) - 1
		color += fmt.Sprintf("%02x", (n*255+limit/2)/limit)
	}
	name := "foreground"
	if param == "11" {
		name = "background"
	}
	return name, color, true
}

func (b *bridge) applyColorReport(value string) error {
	id, report, ok := strings.Cut(value, ":")
	if !ok || !strings.HasPrefix(id, "%") {
		return nil
	}
	name, color, ok := reportedColor(report)
	if !ok {
		return nil
	}
	t, err := b.resolve(id, paneTarget)
	if err != nil {
		return nil // A delayed reply may refer to a closed pane.
	}
	cs := b.state
	cs.mu.Lock()
	if cs.colors == nil {
		cs.colors = make(map[string]M)
	}
	if cs.colors[t.p.Key] == nil {
		cs.colors[t.p.Key] = M{}
	}
	cs.colors[t.p.Key][name] = color
	colors := maps.Clone(cs.colors[t.p.Key])
	cs.mu.Unlock()
	_, err = b.paneCall(t.p, "set_theme", colors)
	return err
}

var optionDefaults = map[string]string{
	"aggressive-resize": "off",
	"automatic-rename":  "off", "base-index": "0", "default-terminal": "tmux-256color",
	"history-limit": "2000", "message-style": "default", "mode-keys": "emacs",
	"mouse": "off", "pane-base-index": "0", "pane-border-status": "off",
	"pane-border-format": "#{pane_index} #{pane_title}", "pane-border-type": "single",
	"pane-scrollbars": "off", "prefix": "C-b", "prefix2": "None", "set-clipboard": "external",
	"set-titles": "off", "status": "on", "status-position": "bottom", "window-size": "latest",
	"allow-rename": "off", "remain-on-exit": "off", "synchronize-panes": "off",
	"extended-keys": "off", "allow-passthrough": "off",
}

func (cs *commandState) setOption(key, name, value string, unset bool) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.fields == nil {
		cs.fields = make(map[string]map[string]string)
	}
	if unset {
		delete(cs.fields[key], name)
		return
	}
	if cs.fields[key] == nil {
		cs.fields[key] = make(map[string]string)
	}
	cs.fields[key][name] = value
}

func (b *bridge) optionCommand(c command) (string, error) {
	set := strings.HasPrefix(c.name, "set-")
	if set && len(c.args) == 0 || len(c.args) > 1 && !set || len(c.args) > 2 {
		return "", errors.New("expected an option name and optional value")
	}
	t := targetSession(b.defaultSession())
	key := ""
	if !c.has('g') && !c.has('s') {
		kind := sessionTarget
		if c.has('w') || strings.Contains(c.name, "-window-") {
			kind = windowTarget
		}
		if c.has('p') {
			kind = paneTarget
		}
		var err error
		t, err = b.resolve(c.get('t'), kind)
		if err != nil {
			if c.has('q') {
				return "", nil
			}
			return "", err
		}
		switch kind {
		case sessionTarget:
			key = t.s.Key
		case windowTarget:
			key = t.w.Key
		case paneTarget:
			key = t.p.Key
		}
	}
	name := c.arg(0)
	if set && !strings.HasPrefix(name, "@") {
		if _, ok := optionDefaults[name]; !ok {
			if c.has('q') {
				return "", nil
			}
			return "", fmt.Errorf("unknown option %q", name)
		}
	}
	layerOption := c.has('p') && name == "@rootshell-minimized" && t.p != nil && t.p.Floating
	b.state.mu.Lock()
	fields := maps.Clone(optionDefaults)
	maps.Copy(fields, b.state.fields[""])
	maps.Copy(fields, b.state.fields[key])
	_, exists := b.state.fields[key][name]
	b.state.mu.Unlock()
	if layerOption {
		fields[name], exists = t.p.Fields[name]
		if !exists {
			delete(fields, name)
		}
	}
	if set {
		if c.has('o') && exists {
			return "", nil
		}
		value := c.arg(1)
		if c.has('F') && t.s != nil {
			value = t.expand(value)
		}
		if len(c.args) == 1 && !c.has('u') {
			if fields[name] == "on" {
				value = "off"
			} else {
				value = "on"
			}
		}
		if c.has('a') {
			value = fields[name] + value
		}
		unset := c.has('u') || c.has('U')
		if layerOption {
			state := "normal"
			if !unset && value != "" && value != "0" && value != "off" {
				state = "minimized"
			}
			_, err := b.mutate(t.s, "session.set_layer_state", M{"layer_id": t.p.Fields["layer_id"], "state": state})
			return "", err
		}
		b.state.setOption(key, name, value, unset)
		if b.gateway != nil {
			b.gateway.changed(b)
		}
		b.changed = true
		return "", nil
	}
	if name != "" {
		val, ok := fields[name]
		if !ok {
			if c.has('q') {
				return "", nil
			}
			return "", fmt.Errorf("unknown option %q", name)
		}
		if c.has('v') {
			return val + "\n", nil
		}
		return name + " " + val + "\n", nil
	}
	var result strings.Builder
	for _, n := range slices.Sorted(maps.Keys(fields)) {
		if !c.has('v') {
			result.WriteString(n + " ")
		}
		result.WriteString(fields[n] + "\n")
	}
	return result.String(), nil
}

// Expose the prefix shortcuts that have direct command equivalents.
// Confirmation prompts and local-only selection modes stay in the TUI.
func listKeys(c command) string {
	if c.has('T') && c.get('T') != "prefix" {
		return ""
	}
	keys := map[string]string{
		"C-b": "send-prefix", "d": "detach-client", "c": "new-window", "n": "next-window", "p": "previous-window",
		"%": "split-window -h", "\"": "split-window -v", "o": "select-pane -t :.+", "z": "resize-pane -Z",
		"Up": "select-pane -U", "Down": "select-pane -D", "Left": "select-pane -L", "Right": "select-pane -R",
		"C-Up": "resize-pane -U", "C-Down": "resize-pane -D", "C-Left": "resize-pane -L", "C-Right": "resize-pane -R",
		"(": "switch-client -p", ")": "switch-client -n", "*": "new-pane", "r": "refresh-client",
	}
	for n := range 10 {
		keys[strconv.Itoa(n)] = "select-window -t :" + strconv.Itoa(n)
	}
	var out strings.Builder
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		if c.arg(0) != "" && c.arg(0) != k {
			continue
		}
		key := k
		if key == "\"" {
			key = "\\\""
		}
		fmt.Fprintf(&out, "%sbind-key -T prefix %s %s\n", c.get('P'), key, keys[k])
		if c.has('1') {
			break
		}
	}
	return out.String()
}
