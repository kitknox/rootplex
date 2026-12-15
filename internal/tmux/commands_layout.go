//go:build tmux

package tmux

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/kitknox/rootplex/internal/wire"
)

func (b *bridge) focus(c command) error {
	kind := windowTarget
	if strings.HasSuffix(c.name, "-pane") {
		kind = paneTarget
	} else if c.name != "select-window" {
		kind = sessionTarget
	}
	t, err := b.resolve(c.get('t'), kind)
	if err != nil {
		return err
	}
	if kind != paneTarget {
		switch {
		case c.name == "next-window" || c.has('n'):
			_, err = b.mutate(t.s, "session.focus_next_window", M{"wrap": true})
		case c.name == "previous-window" || c.has('p'):
			_, err = b.mutate(t.s, "session.focus_previous_window", M{"wrap": true})
		default:
			if c.name == "last-window" || c.has('l') || c.has('T') && t.w == t.s.Active {
				t, err = b.resolve("$"+strconv.Itoa(t.s.ID)+":!", windowTarget)
				if err != nil {
					return err
				}
			}
			_, err = b.mutate(t.s, "session.focus_window", M{"window_id": t.w.Key})
		}
		return err
	}
	if c.has('T') {
		_, err = b.mutate(t.s, "session.set_block_label", M{"block_id": t.p.Key, "label": c.get('T')})
		return err
	}
	err = b.focusPane(c, t)
	if err == nil {
		err = b.restoreActiveWindow(t)
	}
	return err
}

// Pane selection within a background window must not switch windows.
// The backend's focus operation selects both, so restore the user's tab.
func (b *bridge) restoreActiveWindow(t target) error {
	if t.s.Active == nil || t.s.Active == t.w {
		return nil
	}
	_, err := b.mutate(t.s, "session.focus_window", M{"window_id": t.s.Active.Key})
	return err
}

func (b *bridge) focusPane(c command, t target) error {
	var err error
	if c.name == "last-pane" || c.has('l') {
		t, err = b.resolve("@"+strconv.Itoa(t.w.ID)+".!", paneTarget)
		if err != nil {
			return err
		}
	}
	for key, dir := range map[byte]string{'L': "left", 'R': "right", 'U': "up", 'D': "down"} {
		if c.has(key) {
			if t.s.Active != t.w || t.w.Active != t.p {
				if _, err = b.mutate(t.s, "session.focus_block", M{"block_id": t.p.Key}); err != nil {
					return err
				}
			}
			_, err = b.mutate(t.s, "session.focus_direction", M{"direction": dir, "wrap": true})
			return err
		}
	}
	_, err = b.mutate(t.s, "session.focus_block", M{"block_id": t.p.Key})
	if err == nil && t.w.Zoomed && c.has('Z') {
		_, err = b.mutate(t.s, "session.zoom_block", M{"block_id": t.p.Key, "zoom": true})
	}
	return err
}

func (b *bridge) lifecycle(c command) error {
	kind := windowTarget
	if strings.HasSuffix(c.name, "-session") {
		kind = sessionTarget
	}
	if c.name == "kill-pane" {
		kind = paneTarget
	}
	t, err := b.resolve(c.get('t'), kind)
	if err != nil {
		return err
	}
	if strings.HasPrefix(c.name, "rename-") {
		if len(c.args) != 1 || c.arg(0) == "" {
			return errors.New("expected a new name")
		}
		if kind == sessionTarget {
			if other := b.exactSession(c.arg(0)); other != nil && other != t.s {
				return errors.New("session name already in use")
			}
			_, err = b.mutate(t.s, "session.set_label", M{"label": c.arg(0)})
		} else {
			_, err = b.mutate(t.s, "session.set_window_label", M{"window_id": t.w.Key, "label": c.arg(0)})
			if err == nil {
				b.state.setOption(t.w.Key, "automatic-rename", "off", false)
			}
		}
		return err
	}
	if len(c.args) != 0 || c.has('g') || c.has('f') {
		return errors.New("unsupported close selector")
	}
	if c.has('C') {
		return errors.New("notification clearing is unavailable")
	}
	all := c.has('a')
	switch kind {
	case sessionTarget:
		for _, s := range b.sessions {
			if (s == t.s) != all {
				if _, err = b.mutate(s, "session.destroy", M{}); err != nil {
					return err
				}
			}
		}
	case windowTarget:
		for _, w := range t.s.Windows {
			if (w == t.w) != all {
				if _, err = b.mutate(t.s, "session.close_window", M{"window_id": w.Key}); err != nil {
					return err
				}
			}
		}
	case paneTarget:
		for _, p := range t.w.Panes {
			if (p == t.p) != all {
				if _, err = b.mutate(t.s, "block.close", M{"block_id": p.Key}); err != nil {
					return err
				}
			}
		}
	}
	return err
}

func cellCount(spec string, span int) (int, error) {
	val, err := strconv.ParseUint(strings.TrimSuffix(spec, "%"), 10, 16)
	if err != nil || val == 0 {
		return 0, fmt.Errorf("invalid size %q", spec)
	}
	if strings.HasSuffix(spec, "%") {
		if val > 100 {
			return 0, fmt.Errorf("invalid percentage %q", spec)
		}
		return max(1, span*int(val)/100), nil
	}
	return int(val), nil
}

func splitSettings(payload M, c command, p *Pane) error {
	width, height := p.Width, p.Height
	if c.has('f') && p.cell != nil && p.cell.parent != nil {
		// A full-size split wraps the layer's entire layout. The move
		// operation only accepts a block as its destination.
		if c.name != "split-window" {
			return errors.New("full-size moves require a single-pane destination")
		}
		root := p.cell
		for root.parent != nil {
			root = root.parent
		}
		if root.splitID == "" {
			return errors.New("full-size split requires a layout identifier")
		}
		payload["anchor_id"] = root.splitID
		width, height = root.width, root.height
	}
	span := height
	payload["direction"] = "vertical"
	if c.has('h') {
		span = width
		payload["direction"] = "horizontal"
	}
	if span < 3 {
		return errors.New("not enough cells for a split and divider")
	}
	payload["side"] = "after"
	ratio := .5
	if c.has('l') || c.has('p') {
		size := c.get('l')
		if c.has('p') {
			size = c.get('p') + "%"
		}
		n, err := cellCount(size, span)
		if err != nil {
			return err
		}
		if n >= span-1 {
			return errors.New("not enough cells for split")
		}
		ratio = float64(n) / float64(span-1)
	}
	if c.has('b') {
		payload["side"] = "before"
	} else {
		ratio = 1 - ratio
	}
	payload["ratio"] = ratio
	return nil
}

// Floating positions and requested sizes include the surrounding border.
// The backend stores the same outer rectangle in window-relative units.
func newLayerBounds(c command, t target) ([]float64, error) {
	axis := func(size, coordinate byte, limit, span, offset int) (float64, float64, error) {
		if limit < 3 {
			return 0, 0, errors.New("window too small for a floating pane")
		}
		if c.has(size) {
			var err error
			span, err = cellCount(t.expand(c.get(size)), limit)
			if err != nil {
				return 0, 0, err
			}
			if span < 3 || span > limit {
				return 0, 0, errors.New("floating pane must fit inside its window")
			}
		}
		span = max(3, min(limit, span))
		if c.has(coordinate) {
			arg := t.expand(c.get(coordinate))
			n, e := strconv.ParseUint(strings.TrimSuffix(arg, "%"), 10, 16)
			if e != nil {
				return 0, 0, errors.New("invalid floating pane position")
			}
			offset = int(n)
			if strings.HasSuffix(arg, "%") {
				offset = offset * limit / 100
			}
			if offset+span > limit {
				return 0, 0, errors.New("floating pane exceeds window edge")
			}
		}
		offset = min(limit-span, offset)
		return float64(offset) / float64(limit), float64(span) / float64(limit), nil
	}
	x, w, e := axis('x', 'X', t.w.Width, t.w.Width/2+2, 3)
	if e != nil {
		return nil, e
	}
	y, h, e := axis('y', 'Y', t.w.Height, t.w.Height/4+2, 1)
	if e != nil {
		return nil, e
	}
	return []float64{x, y, w, h}, nil
}

func (b *bridge) changeLayout(c command) error {
	kind := windowTarget
	if c.name == "resize-pane" {
		kind = paneTarget
	}
	t, err := b.resolve(c.get('t'), kind)
	if err != nil {
		return err
	}
	if c.has('Z') {
		if _, err = b.mutate(t.s, "session.zoom_block", M{"block_id": t.p.Key, "zoom": !t.w.Zoomed}); err != nil {
			return err
		}
		return b.restoreActiveWindow(t)
	}
	if len(c.args) > 1 {
		return errors.New("too many layout arguments")
	}
	if c.name == "resize-pane" && t.p.Floating {
		return b.adjustLayer(c, t)
	}
	if c.name == "select-layout" {
		var plans []M
		if c.has('E') {
			plans = equalize(t.w)
		} else {
			plans, err = customLayout(t.w, c.arg(0))
			if err != nil {
				return err
			}
		}
		for _, payload := range plans {
			if _, err = b.mutate(t.s, "session.resize_pane", payload); err != nil {
				return err
			}
		}
		return nil
	}
	x, y := t.w.Width, t.w.Height
	var plan []M
	for _, k := range []byte("xyUDLR") {
		if !c.has(k) {
			continue
		}
		vertical := k == 'y' || k == 'U' || k == 'D'
		dim := &x
		if vertical {
			dim = &y
		}
		absolute := k == 'x' || k == 'y'
		var n int
		var e error
		if absolute {
			n, e = cellCount(c.get(k), *dim)
		} else {
			n, e = adjustment(c, k)
		}
		if e != nil {
			return e
		}
		if k == 'U' || k == 'L' {
			n = -n
		}
		if c.name == "resize-window" {
			if absolute {
				*dim = n
			} else {
				*dim += n
			}
		} else {
			payload, e := divider(t.w, t.p, vertical, n, absolute)
			if e != nil {
				return e
			}
			if payload != nil {
				plan = append(plan, payload)
			}
		}
	}
	if c.name == "resize-window" {
		if !validSize(x, y) {
			return errors.New("invalid window dimensions")
		}
		b.rememberSize(t.w.Key, x, y)
		b.forwardResize(t.w, x, y)
		b.changed = true
		return b.resize(t.s.Width, t.s.Height)
	}
	for _, payload := range plan {
		if _, err = b.mutate(t.s, "session.resize_pane", payload); err != nil {
			return err
		}
	}
	return nil
}

func adjustment(c command, key byte) (int, error) {
	spec := c.get(key)
	if c.name == "resize-window" {
		spec = ""
	}
	val, err := strconv.ParseInt(cmp.Or(spec, c.arg(0), "1"), 10, 32)
	if err != nil {
		return 0, errors.New("invalid movement distance")
	}
	return int(val), nil
}

// Floating coordinates track the outside of a one-cell border, while
// the pane geometry describes the terminal inside that border.
func layerBounds(c command, p *Pane) ([]float64, error) {
	root := p.cell
	for root.parent != nil {
		root = root.parent
	}
	axis := func(negative, positive, size, coord byte, start, span, limit int) (float64, float64, error) {
		if limit <= 0 {
			return 0, 0, errors.New("missing window dimensions")
		}
		start, end := max(0, start-1), min(limit, start+span+1)
		if c.has(size) {
			n, err := cellCount(c.get(size), limit)
			if err != nil {
				return 0, 0, err
			}
			end = start + n + 2
		}
		if c.has(coord) {
			n, err := strconv.ParseInt(c.get(coord), 10, 32)
			if err != nil {
				return 0, 0, errors.New("invalid floating pane coordinate")
			}
			start, end = int(n), int(n)+end-start
		}
		for _, edge := range []byte{negative, positive} {
			if !c.has(edge) {
				continue
			}
			delta, err := adjustment(c, edge)
			if err != nil {
				return 0, 0, err
			}
			if c.name == "move-pane" {
				if edge == negative {
					delta = -delta
				}
				start, end = start+delta, end+delta
			} else if edge == negative {
				start -= delta
			} else {
				end += delta
			}
		}
		if c.name == "move-pane" {
			length := min(limit, end-start)
			start = max(0, min(start, limit-length))
			end = start + length
		}
		start, end = max(0, start), min(limit, end)
		if end-start < min(limit, 3) {
			return 0, 0, errors.New("pane too small")
		}
		return float64(start) / float64(limit), float64(end-start) / float64(limit), nil
	}
	x, w, err := axis('L', 'R', 'x', 'X', root.x, root.width, p.Window.Width)
	if err != nil {
		return nil, err
	}
	y, h, err := axis('U', 'D', 'y', 'Y', root.y, root.height, p.Window.Height)
	if err != nil {
		return nil, err
	}
	return []float64{x, y, w, h}, nil
}

func (b *bridge) adjustLayer(c command, t target) error {
	if !t.p.Floating {
		return errors.New("movement requires a floating pane")
	}
	bounds, err := layerBounds(c, t.p)
	if err != nil {
		return err
	}
	_, err = b.mutate(t.s, "session.resize_layer", M{"layer_id": t.p.Fields["layer_id"], "bounds": bounds})
	return err
}

func nextWindow(w *Window) *Window {
	pos := slices.Index(w.Session.Windows, w)
	if pos >= 0 && pos+1 < len(w.Session.Windows) {
		return w.Session.Windows[pos+1]
	}
	return nil
}

func (b *bridge) positionWindow(src *Session, key string, dest *Window, after bool) error {
	payload := M{"window_id": key}
	method := "session.move_window"
	if dest != nil && src != dest.Session {
		payload["to_session_id"] = dest.Session.Key
		method = "session.transfer_window"
	}
	if after && dest != nil {
		dest = nextWindow(dest)
	}
	if dest != nil && dest.Key == key {
		return nil
	}
	if dest != nil {
		payload["before_window_id"] = dest.Key
	}
	_, err := b.mutate(src, method, payload)
	return err
}

func (b *bridge) placeWindow(src *Session, key string, dest target, c command) error {
	if !c.has('a') && !c.has('b') {
		if src == dest.s {
			return b.positionWindow(src, key, nil, false)
		}
		_, err := b.mutate(src, "session.transfer_window", M{"window_id": key, "to_session_id": dest.s.Key})
		return err
	}
	if dest.w == nil {
		return errors.New("no destination window")
	}
	return b.positionWindow(src, key, dest.w, c.has('a'))
}

func (b *bridge) move(c command) (string, error) {
	if c.name == "swap-window" || c.name == "move-window" {
		if c.has('r') {
			// Projection already numbers windows in their layout order.
			return "", nil
		}
		src, err := b.resolve(c.get('s'), windowTarget)
		if err != nil {
			return "", err
		}
		var dst target
		if c.name == "swap-window" {
			dst, err = b.resolve(c.get('t'), windowTarget)
		} else {
			dst, err = b.destination(c, nil)
		}
		if err != nil {
			return "", err
		}
		if c.name == "swap-window" {
			if src.s != dst.s {
				return "", errors.New("cannot swap windows across sessions")
			}
			if src.w == dst.w {
				return "", nil
			}
			active := src.s.Active
			if c.has('d') || active == dst.w {
				active = src.w
			} else if active == src.w {
				active = dst.w
			}
			if src.w.Index > dst.w.Index {
				src, dst = dst, src
			}
			if err := b.positionWindow(dst.s, dst.w.Key, src.w, false); err != nil {
				return "", err
			}
			if nextWindow(src.w) != dst.w {
				if err := b.positionWindow(src.s, src.w.Key, dst.w, true); err != nil {
					return "", err
				}
			}
			if active != nil && active != src.s.Active {
				_, err = b.mutate(src.s, "session.focus_window", M{"window_id": active.Key})
			}
			return "", err
		}
		if err := b.placeWindow(src.s, src.w.Key, dst, c); err != nil {
			return "", err
		}
		if !c.has('d') && dst.s.Active != src.w {
			_, err = b.mutate(dst.s, "session.focus_window", M{"window_id": src.w.Key})
		}
		return "", err
	}
	source := c.get('s')
	src, err := b.resolve(source, paneTarget)
	if err != nil {
		return "", err
	}
	if c.name == "break-pane" {
		if c.has('W') {
			if src.w.Zoomed || src.p.Floating {
				return "", errors.New("only an unzoomed tiled pane can be floated")
			}
			bounds, err := newLayerBounds(c, src)
			if err != nil {
				return "", err
			}
			_, err = b.mutate(src.s, "session.float_block", M{"block_id": src.p.Key, "bounds": bounds})
			if err == nil && !c.has('d') {
				_, err = b.mutate(src.s, "session.focus_block", M{"block_id": src.p.Key})
				if err == nil {
					err = b.restoreActiveWindow(src)
				}
			}
			return "", err
		}
		return b.breakPane(c, src)
	}
	dst, err := b.resolve(c.get('t'), paneTarget)
	if err != nil {
		return "", err
	}
	if c.has('M') || c.has('W') {
		return "", errors.New("unsupported pane movement mode")
	}
	if c.name == "move-pane" {
		for _, k := range []byte("LRUDxXyY") {
			if c.has(k) {
				return "", b.adjustLayer(c, dst)
			}
		}
	}
	if c.name == "swap-pane" && (c.has('U') || c.has('D')) {
		offset := 1
		if c.has('U') {
			offset = -1
		}
		n := len(dst.w.Panes)
		i := slices.Index(dst.w.Panes, dst.p)
		src = targetPane(dst.w.Panes[(i+offset+n)%n])
	}
	if src.s != dst.s {
		return "", errors.New("panes must belong to the same session")
	}
	if c.name == "swap-pane" {
		return "", b.swapPanes(c, src, dst)
	}
	if c.has('P') || c.has('z') {
		if !dst.p.Floating {
			return "", errors.New("stacking requires a floating pane")
		}
		if c.has('P') && c.get('P') != "front" && c.get('P') != "back" {
			return "", errors.New("unsupported stacking position")
		}
		if c.has('z') {
			if _, e := strconv.ParseUint(c.get('z'), 10, 32); e != nil {
				return "", errors.New("invalid stacking index")
			}
		}
		method := "session.raise_layer"
		if c.get('P') == "back" || c.get('z') != "" && c.get('z') != "0" {
			method = "session.lower_layer"
		}
		_, err = b.mutate(dst.s, method, M{"layer_id": dst.p.Fields["layer_id"]})
		return "", err
	}
	if src.p == dst.p && src.p.Floating {
		if src.w.Zoomed {
			return "", errors.New("unzoom the window before tiling this pane")
		}
		for _, p := range src.w.Panes {
			if !p.Floating {
				dst = targetPane(p)
				break
			}
		}
	}
	if src.p == dst.p {
		return "", errors.New("choose another pane as the destination")
	}
	payload := M{"block_id": src.p.Key, "anchor_block_id": dst.p.Key}
	if err := splitSettings(payload, c, dst.p); err != nil {
		return "", err
	}
	_, err = b.mutate(src.s, "session.move_block", payload)
	if err == nil {
		if !c.has('d') {
			_, err = b.mutate(src.s, "session.focus_block", M{"block_id": src.p.Key})
		} else if src.w.Active == src.p {
			_, err = b.mutate(dst.s, "session.focus_block", M{"block_id": dst.w.Active.Key})
			if err == nil && (src.w != src.s.Active || len(src.w.Panes) > 1) {
				err = b.restoreActiveWindow(dst)
			}
		}
	}
	return "", err
}

func (b *bridge) swapPanes(c command, src, dst target) error {
	if src.p == dst.p {
		return nil
	}
	if _, err := b.mutate(src.s, "session.swap_blocks", M{"block_id": src.p.Key, "other_block_id": dst.p.Key}); err != nil {
		return err
	}
	if c.has('d') && src.w == dst.w && (c.has('Z') || !src.w.Zoomed) {
		return nil
	}
	// Follow the pane now occupying each selected slot. With -d, a swap
	// within one window preserves its active pane and optional zoom.
	selectSlot := func(t, other target) error {
		p := other.p
		if c.has('d') && (t.w == other.w || t.w.Active != t.p) {
			p = t.w.Active
		}
		_, err := b.mutate(t.s, "session.focus_block", M{"block_id": p.Key})
		if err == nil && t.w.Zoomed {
			_, err = b.mutate(t.s, "session.zoom_block", M{"block_id": p.Key, "zoom": c.has('Z')})
		}
		return err
	}
	if src.w != dst.w {
		if err := selectSlot(dst, src); err != nil {
			return err
		}
	}
	if err := selectSlot(src, dst); err != nil {
		return err
	}
	return b.restoreActiveWindow(src)
}

// New windows require a block. Move the existing PTY beside a temporary
// anchor, then remove only that anchor once the move has completed.
func (b *bridge) breakPane(c command, src target) (string, error) {
	dst, err := b.destination(c, src.s)
	if err != nil {
		return "", err
	}
	if dst.w == nil && (c.has('a') || c.has('b')) {
		return "", errors.New("no destination window")
	}
	if len(src.w.Panes) == 1 {
		return "", errors.New("use move-window to relocate a single-pane window")
	}
	placeholder := M{"flavor": wire.Terminal + ".shell", "options": M{"shell": "none", "command": []string{"/bin/cat"}}}
	payload := M{"layout": M{"block": placeholder}, "focus": false}
	if c.has('n') {
		payload["window_label"] = c.get('n')
	}
	out, err := b.mutate(src.s, "session.new_window", payload)
	if err != nil {
		return "", err
	}
	ids, _ := out["block_ids"].([]any)
	if len(ids) != 1 {
		return "", errors.New("new window has no anchor")
	}
	anchor, _ := ids[0].(string)
	_, moveErr := b.mutate(src.s, "session.move_block", M{"block_id": src.p.Key, "anchor_block_id": anchor, "direction": "horizontal", "side": "after", "ratio": .5})
	_, closeErr := b.mutate(src.s, "block.close", M{"block_id": anchor})
	if err := errors.Join(moveErr, closeErr); err != nil {
		return "", err
	}
	if c.has('d') && src.s.Active != nil {
		if _, err = b.mutate(src.s, "session.focus_window", M{"window_id": src.s.Active.Key}); err != nil {
			return "", err
		}
	}
	if dst.s != src.s || c.has('a') || c.has('b') {
		if err = b.placeWindow(src.s, modelText(out, "window_id"), dst, c); err != nil {
			return "", err
		}
	}
	if !c.has('d') {
		if _, err = b.mutate(dst.s, "session.focus_block", M{"block_id": src.p.Key}); err != nil {
			return "", err
		}
	}
	if !c.has('P') {
		return "", nil
	}
	if err := b.reload(); err != nil {
		return "", err
	}
	p := b.paneByKey(src.p.Key)
	if p == nil {
		return "", errors.New("moved pane is no longer available")
	}
	return targetPane(p).expand(cmp.Or(c.get('F'), "#{session_name}:#{window_index}.#{pane_index}")) + "\n", nil
}
