//go:build tmux

package tmux

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

func (n *layoutCell) resize(ratio float64) M {
	before, after := n.before, n.after
	for before.pane == nil {
		before = before.after
	}
	for after.pane == nil {
		after = after.before
	}
	direction := "horizontal"
	if n.vertical {
		direction = "vertical"
	}
	return M{"before_block_id": before.pane.Key, "after_block_id": after.pane.Key, "direction": direction, "ratio": ratio}
}

// Relative adjustments move the nearest parallel divider. Absolute adjustments
// resize the target, reversing the sign on the far side of the divider.
func divider(w *Window, p *Pane, vertical bool, delta int, absolute bool) (M, error) {
	if p == nil || p.Window != w || p.cell == nil {
		return nil, errors.New("pane has no placement in this window")
	}
	child := p.cell
	for child.parent != nil && child.parent.vertical != vertical {
		child = child.parent
	}
	n := child.parent
	if n == nil {
		return nil, nil
	}
	space := n.span() - 1
	size := n.before.width
	if vertical {
		size = n.before.height
	}
	if !absolute {
		size += max(-space, min(space, delta))
	} else if child == n.after {
		size = space - max(0, delta)
	} else {
		size = delta
	}
	size = max(n.limitsFirst(), min(space-n.limitsLast(), size))
	return n.resize(float64(size) / float64(space)), nil
}

// Equalize contiguous, parallel splits as one run of cells. For example
// (A | (B | C)) should allot a third of the width to each pane.
func equalize(w *Window) []M {
	var plan []M
	var visit func(n *layoutCell)
	visit = func(n *layoutCell) {
		if n == nil || n.pane != nil {
			return
		}
		var children []*layoutCell
		var collect func(*layoutCell)
		collect = func(c *layoutCell) {
			if c.pane != nil || c.vertical != n.vertical {
				children = append(children, c)
				return
			}
			collect(c.before)
			collect(c.after)
		}
		collect(n)
		space := n.span() - len(children) + 1
		offset := 0
		var count func(*layoutCell) int
		count = func(c *layoutCell) int {
			if c.pane != nil || c.vertical != n.vertical {
				sz := space / len(children)
				if offset < space%len(children) {
					sz++
				}
				offset++
				visit(c)
				return sz
			}
			a, b := count(c.before), count(c.after)
			plan = append(plan, c.resize(float64(a)/float64(a+b)))
			return a + b + 1
		}
		count(n)
	}
	visit(w.root)
	return plan
}

type layoutReader struct {
	rest string
}

func (r *layoutReader) take(ch byte) bool {
	if len(r.rest) == 0 || r.rest[0] != ch {
		return false
	}
	r.rest = r.rest[1:]
	return true
}

func (r *layoutReader) number() int {
	i := 0
	for i < len(r.rest) && r.rest[i] >= '0' && r.rest[i] <= '9' {
		i++
	}
	v, e := strconv.ParseUint(r.rest[:i], 10, 32)
	if e != nil {
		return -1
	}
	r.rest = r.rest[i:]
	return int(v)
}

func (r *layoutReader) node(depth int) *layoutNode {
	if depth > 1024 {
		return nil
	}
	n := &layoutNode{Width: r.number()}
	if !r.take('x') {
		return nil
	}
	n.Height = r.number()
	if !r.take(',') {
		return nil
	}
	n.X = r.number()
	if !r.take(',') {
		return nil
	}
	n.Y = r.number()
	end := byte('}')
	switch {
	case r.take('{'):
		n.Kind = "h"
	case r.take('['):
		n.Kind, end = "v", ']'
	default:
		n.Kind = "p"
		// A leaf may omit its pane ID. In that case the next comma
		// separates siblings and the number is the next width.
		save := r.rest
		if r.take(',') {
			if r.number() < 0 {
				return nil
			}
			if strings.HasPrefix(r.rest, "x") {
				r.rest = save
			}
		}
		return n
	}
	for {
		child := r.node(depth + 1)
		if child == nil {
			return nil
		}
		n.Children = append(n.Children, child)
		if r.take(end) {
			return n
		}
		if !r.take(',') {
			return nil
		}
	}
}

func parseLayout(s string) *layoutNode {
	if len(s) > 256<<10 || len(s) < 6 {
		return nil
	}
	if s[0] == '{' {
		var document layoutV2
		if json.Unmarshal([]byte(s), &document) != nil || document.Version != 2 {
			return nil
		}
		return document.Layout
	}
	check, err := strconv.ParseUint(s[:4], 16, 16)
	if err != nil || s[4] != ',' || uint16(check) != layoutChecksum(s[5:]) {
		return nil
	}
	r := layoutReader{s[5:]}
	n := r.node(0)
	if len(r.rest) > 0 {
		return nil
	}
	return n
}

// Validate all supplied rectangles before issuing a single resize request.
func (n *layoutNode) valid(depth int) bool {
	if n == nil || n.Z != nil || depth > 1024 || n.X < 0 || n.Y < 0 || n.Width < 1 || n.Width > 65535 || n.Height < 1 || n.Height > 65535 {
		return false
	}
	if n.Kind == "p" {
		return len(n.Children) == 0
	}
	if n.Kind != "v" && n.Kind != "h" || len(n.Children) < 2 {
		return false
	}
	x, y := n.X, n.Y
	for _, child := range n.Children {
		if !child.valid(depth+1) || child.X != x || child.Y != y {
			return false
		}
		if n.Kind == "v" {
			if child.Width != n.Width {
				return false
			}
			y += child.Height + 1
		} else {
			if child.Height != n.Height {
				return false
			}
			x += child.Width + 1
		}
	}
	if n.Kind == "v" {
		return y-1 == n.Y+n.Height
	}
	return x-1 == n.X+n.Width
}

// A JSON window with overlays wraps its tiled tree and overlay leaves in
// a common root. Only tiled children share dividers. Reject requests to
// change overlay geometry here instead of moving the wrong pane.
func (n *layoutNode) tiled(w *Window) *layoutNode {
	if n == nil || n.Kind != "h" || len(n.Children) < 2 || n.Children[1] == nil || n.Children[1].Z == nil {
		return n
	}
	root := n.Children[0]
	if root == nil || n.Z != nil || n.X != 0 || n.Y != 0 || root.Width != n.Width || root.Height != n.Height {
		return nil
	}
	i := 1
	for _, p := range w.Panes {
		if !p.Floating {
			continue
		}
		if i >= len(n.Children) {
			return nil
		}
		f := n.Children[i]
		if f == nil || f.Kind != "p" || len(f.Children) != 0 || f.Z == nil || *f.Z != p.z ||
			f.ID != "%"+strconv.Itoa(p.ID) || f.Width != p.cell.width || f.Height != p.cell.height ||
			f.X != p.cell.x || f.Y != p.cell.y {
			return nil
		}
		i++
	}
	if i != len(n.Children) {
		return nil
	}
	return root
}

// Flat runs of equal-direction siblings and nested binary splits describe
// the same geometry. Consume one rectangle per perpendicular subtree.
func customLayout(w *Window, spec string) ([]M, error) {
	n := parseLayout(spec).tiled(w)
	if !n.valid(0) || n.X != 0 || n.Y != 0 {
		return nil, errors.New("invalid layout geometry or checksum")
	}
	var plan []M
	var match func(*layoutCell, *layoutNode) bool
	match = func(c *layoutCell, node *layoutNode) bool {
		if c == nil || node == nil {
			return false
		}
		if c.pane != nil {
			return node.Kind == "p"
		}
		if node.Kind == "p" || (node.Kind == "v") != c.vertical {
			return false
		}
		var run []*layoutNode
		var collect func(*layoutNode)
		collect = func(p *layoutNode) {
			if p.Kind != node.Kind {
				run = append(run, p)
				return
			}
			for _, child := range p.Children {
				collect(child)
			}
		}
		collect(node)
		var consume func(*layoutCell) int
		consume = func(k *layoutCell) int {
			if k.pane != nil || k.vertical != c.vertical {
				if len(run) == 0 || !match(k, run[0]) {
					return 0
				}
				first := run[0]
				run = run[1:]
				if c.vertical {
					return first.Height
				}
				return first.Width
			}
			a, b := consume(k.before), consume(k.after)
			if a == 0 || b == 0 {
				return 0
			}
			plan = append(plan, k.resize(float64(a)/float64(a+b)))
			return a + b + 1
		}
		return consume(c) > 0 && len(run) == 0
	}
	if !match(w.root, n) {
		return nil, errors.New("layout does not match the window's pane arrangement")
	}
	return plan, nil
}
