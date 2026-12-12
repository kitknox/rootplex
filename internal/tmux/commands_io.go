//go:build tmux

package tmux

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// A screen contains physical rows. Start and end indices are measured
// from the viewport top even if the caller wants soft wraps joined.
type captureScreen struct {
	rows    []string
	soft    []bool
	history int
}

func (b *bridge) readScreen(p *Pane, saved, styled, includeHistory bool) (captureScreen, error) {
	cacheKey := p.Key + ":" + strconv.FormatBool(styled)
	primary, cached := b.captureCache[cacheKey]
	if saved && cached {
		return primary.viewport(), nil
	}
	feed := b.streams[p.Key]
	if feed == nil {
		var err error
		feed, _, err = b.openFeed(p)
		if err != nil {
			return captureScreen{}, err
		}
		defer feed.close()
	}
	alternate := feed.mirror.ControlState("alternate_on")["alternate_on"] == "1"
	if saved && !alternate {
		return captureScreen{}, errNoSavedScreen
	}
	var screen captureScreen
	var err error
	if !saved {
		screen.rows, screen.soft, screen.history, err = feed.mirror.ControlRows(false, styled)
		if err != nil || !alternate || !includeHistory {
			return screen, err
		}
	}
	// The active application occupies the viewport only. Its scrollback
	// belongs to the primary grid at the same offset in the live stream.
	if !cached {
		primary.rows, primary.soft, primary.history, err = feed.mirror.ControlRows(true, styled)
		if err != nil {
			return captureScreen{}, err
		}
		if b.captureCache != nil {
			// Keep at most one saved grid, even in a very long batch.
			clear(b.captureCache)
			b.captureCache[cacheKey] = primary
		}
	}
	if saved {
		return primary.viewport(), nil
	}
	screen.rows = slices.Concat(primary.rows[:primary.history], screen.rows[screen.history:])
	screen.soft = slices.Concat(primary.soft[:primary.history], screen.soft[screen.history:])
	screen.history = primary.history
	return screen, nil
}

func (s captureScreen) viewport() captureScreen {
	return captureScreen{s.rows[s.history:], s.soft[s.history:], 0}
}

var errNoSavedScreen = errors.New("pane has no saved screen")

func captureRange(count, live int, start, end string) (int, int, error) {
	index := func(s string, def, edge int) (int, error) {
		switch s {
		case "":
			return def, nil
		case "-":
			return edge, nil
		default:
			n, err := strconv.ParseInt(s, 10, 32)
			if err != nil {
				return 0, fmt.Errorf("invalid capture line %q", s)
			}
			return live + int(n), nil
		}
	}
	first, err := index(start, live, 0)
	if err != nil {
		return 0, 0, err
	}
	last, err := index(end, count-1, count-1)
	if err != nil {
		return 0, 0, err
	}
	if first > last {
		first, last = last, first
	}
	return min(count, max(0, first)), min(count, max(0, last+1)), nil
}

func escapedCapture(line string) string {
	var out strings.Builder
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c < 32 || c == 127 || c == '\\' {
			fmt.Fprintf(&out, "\\%03o", c)
		} else {
			out.WriteByte(c)
		}
	}
	return out.String()
}

func (b *bridge) capture(c command) (string, error) {
	t, err := b.resolve(c.get('t'), paneTarget)
	if err != nil {
		return "", err
	}
	if c.has('P') && !c.has('H') {
		feed := b.streams[t.p.Key]
		if feed == nil {
			feed, _, err = b.openFeed(t.p)
			if err != nil {
				return "", err
			}
			defer feed.close()
		}
		pending, err := feed.mirror.ControlPending()
		if err != nil {
			return "", err
		}
		var text string
		if c.has('C') {
			text = escapeOutput(pending, true)
		} else {
			text = string(pending)
		}
		if c.has('p') {
			return strings.TrimSuffix(text, "\n") + "\n", nil
		}
		return "", b.state.putBuffer(c.get('b'), text, false)
	}
	screen, err := b.readScreen(t.p, c.has('a'), c.has('e'), strings.HasPrefix(c.get('S'), "-") || strings.HasPrefix(c.get('E'), "-"))
	if errors.Is(err, errNoSavedScreen) && c.has('q') {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	text, err := screen.render(c)
	if err != nil {
		return "", err
	}
	if c.has('p') {
		return text, nil
	}
	return "", b.state.putBuffer(c.get('b'), text, false)
}

func (screen captureScreen) render(c command) (string, error) {
	first, stop, err := captureRange(len(screen.rows), screen.history, c.get('S'), c.get('E'))
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for i := first; i < stop; i++ {
		row := screen.rows[i]
		if !c.has('N') && !c.has('J') {
			row = strings.TrimRight(row, " ")
		}
		if c.has('C') {
			row = escapedCapture(row)
		}
		out.WriteString(row)
		if !c.has('J') || !screen.soft[i] || i+1 == stop {
			out.WriteByte('\n')
		}
	}
	return out.String(), nil
}

func (b *bridge) writePane(p *Pane, raw string) error {
	if !utf8.ValidString(raw) {
		return errors.New("pane input must contain complete UTF-8 characters")
	}
	for raw != "" {
		n := min(len(raw), 128<<10)
		for n < len(raw) && !utf8.RuneStart(raw[n]) {
			n--
		}
		if _, e := b.paneCall(p, "write", M{"data": raw[:n]}); e != nil {
			return e
		}
		raw = raw[n:]
	}
	return nil
}

// A control client may split a UTF-8 character between successive -H
// messages. Keep only its incomplete suffix until the next chunk for
// this pane. The downstream JSON string must consist of complete runes.
func (b *bridge) keyBytes(p *Pane, raw string) (string, error) {
	if suffix := b.inputTail[p.Key]; suffix != "" {
		delete(b.inputTail, p.Key)
		raw = suffix + raw
	}
	start := len(raw)
	for i := len(raw) - 1; i >= 0 && len(raw)-i < utf8.UTFMax; i-- {
		if utf8.RuneStart(raw[i]) {
			if !utf8.FullRuneInString(raw[i:]) {
				start = i
			}
			break
		}
	}
	if !utf8.ValidString(raw[:start]) {
		return "", errors.New("invalid UTF-8 key sequence")
	}
	if start < len(raw) {
		if b.inputTail == nil {
			b.inputTail = make(map[string]string)
		}
		b.inputTail[p.Key] = strings.Clone(raw[start:])
	}
	return raw[:start], nil
}

func (b *bridge) inputEvent(p *Pane, kind string, data M) error {
	_, err := b.call("block.event", M{"session_id": p.Window.Session.Key, "block_id": p.Key, "event": M{"type": kind, "payload": data}})
	return err
}

var specialKeys = map[string]string{
	"up": "arrow_up", "down": "arrow_down", "left": "arrow_left", "right": "arrow_right",
	"home": "home", "end": "end", "insert": "insert", "ic": "insert", "dc": "delete", "delete": "delete",
	"ppage": "page_up", "pageup": "page_up", "npage": "page_down", "pagedown": "page_down",
	"enter": "enter", "tab": "tab", "btab": "tab", "bspace": "backspace", "backspace": "backspace", "escape": "escape", "space": "space",
}

func inputKey(key string) (string, M) {
	if strings.HasPrefix(key, "0x") {
		if n, err := strconv.ParseUint(key[2:], 16, 32); err == nil && utf8.ValidRune(rune(n)) {
			return string(rune(n)), nil
		}
	}
	raw := key
	if len(key) == 2 && key[0] == '^' {
		key = "C-" + key[1:]
	}
	var mods []string
	for len(key) > 2 && key[1] == '-' {
		switch key[0] {
		case 'C', 'c':
			mods = append(mods, "ctrl")
		case 'M', 'm':
			mods = append(mods, "alt")
		case 'S', 's':
			mods = append(mods, "shift")
		default:
			return raw, nil
		}
		key = key[2:]
	}
	k := strings.ToLower(key)
	if len(mods) == 0 {
		switch k {
		case "enter":
			return "\r", nil
		case "tab":
			return "\t", nil
		case "space":
			return " ", nil
		case "escape":
			return "\x1b", nil
		case "bspace", "backspace":
			return "\x7f", nil
		}
	}
	if k == "btab" {
		mods = append(mods, "shift")
	}
	name := specialKeys[k]
	if strings.HasPrefix(k, "f") {
		if n, err := strconv.Atoi(k[1:]); err == nil && n >= 1 && n <= 25 {
			name = k
		}
	}
	if name != "" {
		return "", M{"key": name, "mods": strings.Join(mods, "+")}
	}
	if len(mods) > 0 && utf8.RuneCountInString(key) == 1 {
		if slices.Contains(mods, "shift") {
			key = strings.ToUpper(key)
		}
		if slices.Contains(mods, "ctrl") {
			switch {
			case key == "?":
				key = "\x7f"
			case key == " ":
				key = "\x00"
			case len(key) == 1 && key[0] >= '@' && key[0] <= '~':
				key = string([]byte{key[0] & 31})
			default:
				return raw, nil
			}
		}
		if slices.Contains(mods, "alt") {
			key = "\x1b" + key
		}
		return key, nil
	}
	return raw, nil
}

func (b *bridge) sendKeys(c command, t target) error {
	if c.has('X') || c.has('M') {
		return errors.New("input mode not available through this connection")
	}
	count := 1
	if c.has('N') {
		count, _ = strconv.Atoi(c.get('N'))
		if count < 1 || count > 10000 {
			return errors.New("invalid key repetition count")
		}
	}
	if c.name == "send-prefix" {
		c.args = []string{cmp.Or(t.s.Fields["prefix"], "C-b")}
		if c.has('2') {
			c.args = []string{t.s.Fields["prefix2"]}
		}
	}
	if c.has('R') {
		if _, err := b.paneCall(t.p, "reset", M{}); err != nil {
			return err
		}
	}
	var bytes strings.Builder
	flush := func() error {
		if bytes.Len() == 0 {
			return nil
		}
		raw := bytes.String()
		bytes.Reset()
		if b.control && c.has('H') {
			var err error
			raw, err = b.keyBytes(t.p, raw)
			if err != nil {
				return err
			}
		}
		return b.writePane(t.p, raw)
	}
	for range count {
		for _, key := range c.args {
			if c.has('F') {
				key = t.expand(key)
			}
			switch {
			case c.has('H'):
				val, err := strconv.ParseUint(key, 16, 8)
				if err != nil {
					return fmt.Errorf("invalid input byte %q", key)
				}
				bytes.WriteByte(byte(val))
			case c.has('l'):
				bytes.WriteString(key)
			default:
				raw, event := inputKey(key)
				if event == nil {
					bytes.WriteString(raw)
				} else {
					if err := flush(); err != nil {
						return err
					}
					if err := b.inputEvent(t.p, "key", event); err != nil {
						return err
					}
				}
			}
		}
		if bytes.Len() >= 128<<10 {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush()
}

func (cs *commandState) putBuffer(name, data string, appendOld bool) error {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.buffers == nil {
		cs.buffers = make(map[string]string)
	}
	if name == "" {
		for {
			name = "buffer" + strconv.FormatUint(cs.nextBuffer, 10)
			cs.nextBuffer++
			if _, ok := cs.buffers[name]; !ok {
				break
			}
		}
	}
	if appendOld {
		data = cs.buffers[name] + data
	}
	if len(data) > 32<<20 {
		return errors.New("paste buffer exceeds 32 MiB")
	}
	cs.buffers[name] = data
	if i := slices.Index(cs.bufferOrder, name); i >= 0 {
		cs.bufferOrder = slices.Delete(cs.bufferOrder, i, i+1)
	}
	cs.bufferOrder = append(cs.bufferOrder, name)
	total := 0
	for i := len(cs.bufferOrder) - 1; i >= 0; i-- {
		total += len(cs.buffers[cs.bufferOrder[i]])
		if total > 64<<20 || len(cs.bufferOrder)-i > 50 {
			for _, old := range cs.bufferOrder[:i+1] {
				delete(cs.buffers, old)
			}
			cs.bufferOrder = cs.bufferOrder[i+1:]
			break
		}
	}
	return nil
}

func (b *bridge) bufferCommand(c command) (string, error) {
	cs := b.state
	name := c.get('b')
	if c.name == "set-buffer" {
		if len(c.args) != 1 {
			return "", errors.New("expected buffer text")
		}
		return "", cs.putBuffer(name, c.arg(0), c.has('a'))
	}
	cs.mu.Lock()
	if c.name == "list-buffers" {
		defer cs.mu.Unlock()
		var list strings.Builder
		for i := len(cs.bufferOrder) - 1; i >= 0; i-- {
			key := cs.bufferOrder[i]
			tmpl := cmp.Or(c.get('F'), "#{buffer_name}: #{buffer_size} bytes")
			list.WriteString(strings.NewReplacer("#{buffer_name}", key, "#{buffer_size}", strconv.Itoa(len(cs.buffers[key])), "#{buffer_sample}", strconv.Quote(cs.buffers[key][:min(50, len(cs.buffers[key]))])).Replace(tmpl) + "\n")
		}
		return list.String(), nil
	}
	if name == "" && len(cs.bufferOrder) > 0 {
		name = cs.bufferOrder[len(cs.bufferOrder)-1]
	}
	data, ok := cs.buffers[name]
	if ok && c.name == "delete-buffer" {
		delete(cs.buffers, name)
		i := slices.Index(cs.bufferOrder, name)
		cs.bufferOrder = slices.Delete(cs.bufferOrder, i, i+1)
	}
	cs.mu.Unlock()
	if !ok {
		return "", fmt.Errorf("no paste buffer %q", name)
	}
	switch c.name {
	case "show-buffer":
		if b.control && !strings.HasSuffix(data, "\n") {
			data += "\n"
		}
		return data, nil
	case "paste-buffer":
		t, err := b.resolve(c.get('t'), paneTarget)
		if err != nil {
			return "", err
		}
		original := data
		if !c.has('r') {
			sep := "\r"
			if c.has('s') {
				sep = c.get('s')
			}
			data = strings.ReplaceAll(data, "\n", sep)
		}
		if c.has('p') {
			err = b.inputEvent(t.p, "paste", M{"text": data})
		} else {
			err = b.writePane(t.p, data)
		}
		if err == nil && c.has('d') {
			cs.mu.Lock()
			if current, ok := cs.buffers[name]; ok && current == original {
				delete(cs.buffers, name)
				i := slices.Index(cs.bufferOrder, name)
				cs.bufferOrder = slices.Delete(cs.bufferOrder, i, i+1)
			}
			cs.mu.Unlock()
		}
		return "", err
	}
	return "", nil
}
