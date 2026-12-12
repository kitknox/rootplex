//go:build tmux

package tmux

import (
	"encoding/json"
	"fmt"
	"math/bits"
	"strconv"
	"strings"
)

func layout(w *Window) string        { return windowLayout(w, false) }
func visibleLayout(w *Window) string { return windowLayout(w, true) }

func windowLayout(w *Window, visible bool) string {
	if w == nil || w.Active == nil {
		return ""
	}
	root := w.root
	zoom := visible && w.ZoomPane != nil
	if zoom {
		root = &layoutCell{pane: w.ZoomPane, width: w.Width, height: w.Height}
	}
	if w.jsonLayouts() {
		return jsonLayout(w, root, zoom && !w.tiledZoom)
	}
	// The classic layout has no representation for an overlay. In a
	// floating-only window expose the focused pane as the whole window.
	if root == nil {
		root = &layoutCell{pane: w.Active, width: w.Width, height: w.Height}
	}
	var b strings.Builder
	root.appendLayout(&b)
	body := b.String()
	return fmt.Sprintf("%04x,%s", layoutChecksum(body), body)
}

func layoutChecksum(body string) uint16 {
	var sum uint16
	for i := range len(body) {
		sum = bits.RotateLeft16(sum, -1) + uint16(body[i])
	}
	return sum
}

func (n *layoutCell) appendLayout(b *strings.Builder) {
	fmt.Fprintf(b, "%dx%d,%d,%d", n.width, n.height, n.x, n.y)
	if n.pane != nil {
		fmt.Fprintf(b, ",%d", n.pane.ID)
		return
	}
	open, close := byte('{'), byte('}')
	if n.vertical {
		open, close = '[', ']'
	}
	b.WriteByte(open)
	n.before.appendLayout(b)
	b.WriteByte(',')
	n.after.appendLayout(b)
	b.WriteByte(close)
}

type layoutV2 struct {
	Version int         `json:"V"`
	Layout  *layoutNode `json:"L"`
}

type layoutNode struct {
	Kind     string        `json:"t"`
	Width    int           `json:"w"`
	Height   int           `json:"h"`
	X        int           `json:"x"`
	Y        int           `json:"y"`
	Active   bool          `json:"a,omitempty"`
	Index    *int          `json:"i,omitempty"`
	Z        *int          `json:"z,omitempty"`
	ID       string        `json:"I,omitempty"`
	Children []*layoutNode `json:"c,omitempty"`
}

func (n *layoutCell) node() *layoutNode {
	out := &layoutNode{Width: n.width, Height: n.height, X: n.x, Y: n.y}
	if p := n.pane; p != nil {
		out.Kind, out.Index, out.ID, out.Active = "p", &p.Index, "%"+strconv.Itoa(p.ID), p == p.Window.Active
		return out
	}
	out.Kind = "h"
	if n.vertical {
		out.Kind = "v"
	}
	out.Children = []*layoutNode{n.before.node(), n.after.node()}
	return out
}

func jsonLayout(w *Window, root *layoutCell, hideFloats bool) string {
	var layers []*layoutNode
	if root != nil {
		layers = append(layers, root.node())
	}
	if !hideFloats {
		// Layer order is back-to-front. Floating leaves are absolute rectangles
		// in the window, with zero denoting the top of the stack.
		for _, p := range w.Panes {
			if p.Floating {
				leaf := p.cell.node()
				leaf.Z = &p.z
				layers = append(layers, leaf)
			}
		}
	}
	if len(layers) == 0 {
		return ""
	}
	top := layers[0]
	if len(layers) > 1 {
		top = &layoutNode{Kind: "h", Width: w.Width, Height: w.Height, Children: layers}
	}
	buf, _ := json.Marshal(layoutV2{Version: 2, Layout: top})
	return string(buf)
}
