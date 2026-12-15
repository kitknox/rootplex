//go:build tmux

package tmux

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kitknox/rootplex/internal/wire"
)

// Each listener retains one identity table across clients. An index is a
// position within a particular view, while an ID survives a move or rename.
type idMap struct {
	mu                       sync.Mutex
	sessions, windows, panes map[string]int
}

func (ids *idMap) assign(table *map[string]int, key string) int {
	ids.mu.Lock()
	defer ids.mu.Unlock()
	if *table == nil {
		*table = make(map[string]int)
	}
	if id, ok := (*table)[key]; ok {
		return id
	}
	id := len(*table)
	(*table)[key] = id
	return id
}

func (ids *idMap) sessionID(key string) int { return ids.assign(&ids.sessions, key) }
func (ids *idMap) windowID(key string) int  { return ids.assign(&ids.windows, key) }
func (ids *idMap) paneID(key string) int    { return ids.assign(&ids.panes, key) }

type Session struct {
	ID, Width, Height int
	Key, Name         string
	Windows           []*Window
	Active            *Window
	Fields            map[string]string
}

type Window struct {
	Session                  *Session
	ID, Index, Width, Height int
	Key, Name                string
	Panes                    []*Pane
	Active, ZoomPane         *Pane
	Zoomed, NewLayouts       bool
	Fields                   map[string]string
	root                     *layoutCell
	overlays                 []*layoutCell
	tiledZoom                bool
}

type Pane struct {
	Window                         *Window
	ID, Index, Width, Height, X, Y int
	Key, Name                      string
	Floating                       bool
	owner                          string
	z                              int
	Fields                         map[string]string
	cell                           *layoutCell
}

type layoutCell struct {
	parent, before, after *layoutCell
	pane                  *Pane
	splitID               string
	vertical              bool
	ratio                 float64
	bounds                any
	x, y, width, height   int
	minWidth, minHeight   int
}

func modelText(m M, key string) string {
	s, _ := m[key].(string)
	return s
}

func modelMaps(data any) []M {
	if values, ok := data.([]M); ok {
		return values
	}
	values, _ := data.([]any)
	out := make([]M, 0, len(values))
	for _, v := range values {
		if m, ok := v.(M); ok {
			out = append(out, m)
		}
	}
	return out
}

var started = strconv.FormatInt(time.Now().Unix(), 10)

// A UUIDv7 carries its creation time in its first 48 bits.
func creationTime(key string) string {
	_, id, _ := strings.Cut(key, ":")
	if len(id) == 36 && id[14] == '7' {
		if ms, err := strconv.ParseInt(id[:8]+id[9:13], 16, 64); err == nil {
			return strconv.FormatInt(ms/1000, 10)
		}
	}
	return started
}

func buildSession(listEntry, view M, ids *idMap, width, height int) *Session {
	key := cmp.Or(modelText(view, "session_id"), modelText(listEntry, "session_id"))
	s := &Session{
		Key: key, ID: ids.sessionID(key), Width: max(width, 1), Height: max(height, 1),
		Name:   cmp.Or(modelText(view, "label"), modelText(listEntry, "label")),
		Fields: map[string]string{"session_created": creationTime(key)},
	}
	if s.Name == "" {
		s.Name = strconv.Itoa(s.ID)
	}
	for _, item := range modelMaps(view["windows"]) {
		key := modelText(item, "window_id")
		w := &Window{Session: s, Key: key, ID: ids.windowID(key), Index: len(s.Windows),
			Width: s.Width, Height: s.Height, Name: modelText(item, "label"),
			Fields: map[string]string{"window_created": creationTime(key)},
		}
		for _, layer := range modelMaps(item["layers"]) {
			blocks := make(map[string]M)
			for _, block := range modelMaps(layer["blocks"]) {
				blocks[modelText(block, "block_id")] = block
			}
			floating := layer["kind"] == "floating"
			node, _ := layer["layout"].(M)
			first := len(w.Panes)
			root := w.readSplit(node, blocks, ids, floating)
			if root == nil {
				continue
			}
			for _, pane := range w.Panes[first:] {
				pane.Fields["layer_id"] = modelText(layer, "layer_id")
				if floating && layer["state"] == "minimized" {
					pane.Fields["@rootshell-minimized"] = "1"
				}
			}
			if floating {
				root.bounds = layer["bounds"]
				w.overlays = append(w.overlays, root)
			} else {
				w.root = root
			}
		}
		if len(w.Panes) == 0 {
			continue
		}
		zoom := modelText(item, "zoomed_block_id")
		focus := cmp.Or(zoom, modelText(item, "focused_block_id"))
		w.tiledZoom = zoom == "" && modelText(item, "tiled_zoomed_block_id") != ""
		zoom = cmp.Or(zoom, modelText(item, "tiled_zoomed_block_id"))
		w.Active = w.Panes[0]
		z := 0
		for i := len(w.Panes) - 1; i >= 0; i-- {
			p := w.Panes[i]
			if p.Floating {
				p.z = z
				z++
			}
		}
		for _, p := range w.Panes {
			if !p.Floating {
				p.z = z + 1
			}
			if p.Key == zoom {
				w.Zoomed, w.ZoomPane = true, p
			}
			if p.Key == focus {
				w.Active = p
			}
		}
		w.setDimensions(s.Width, s.Height)
		s.Windows = append(s.Windows, w)
		if s.Active == nil || w.Key == modelText(view, "active_window_id") {
			s.Active = w
		}
	}
	return s
}

// Keep saved and visible rectangles separate when an overlay has focus
// above a tiled zoom, including after a per-window size change.
func (w *Window) setDimensions(width, height int) {
	w.Width, w.Height = max(width, 1), max(height, 1)
	if w.root != nil {
		w.Width, w.Height = max(w.Width, w.root.minWidth), max(w.Height, w.root.minHeight)
		w.root.place(0, 0, w.Width, w.Height)
	}
	for _, root := range w.overlays {
		root.place(floatingBounds(root.bounds, w.Width, w.Height))
	}
	if p := w.ZoomPane; p != nil {
		p.X, p.Y, p.Width, p.Height = 0, 0, w.Width, w.Height
	}
}

func (w *Window) readSplit(node M, blocks map[string]M, ids *idMap, floating bool) *layoutCell {
	if key := modelText(node, "block_id"); key != "" {
		block := blocks[key]
		if flavor := modelText(block, "flavor"); flavor != "" && !strings.HasPrefix(flavor, wire.Terminal+".") {
			return nil
		}
		p := &Pane{Key: key, ID: ids.paneID(key), Name: modelText(block, "label"), Index: len(w.Panes),
			Window: w, Floating: floating, owner: modelText(block, "owner"), Fields: make(map[string]string)}
		p.cell = &layoutCell{pane: p, minWidth: 1, minHeight: 1}
		w.Panes = append(w.Panes, p)
		return p.cell
	}
	split, _ := node["split"].(M)
	if split == nil {
		return nil
	}
	before, _ := split["before"].(M)
	after, _ := split["after"].(M)
	a := w.readSplit(before, blocks, ids, floating)
	b := w.readSplit(after, blocks, ids, floating)
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	ratio, _ := split["ratio"].(float64)
	if !(ratio > 0 && ratio < 1) {
		ratio = .5
	}
	n := &layoutCell{before: a, after: b, splitID: modelText(split, "split_id"), vertical: split["direction"] == "vertical", ratio: ratio}
	a.parent, b.parent = n, n
	n.minWidth, n.minHeight = max(a.minWidth, b.minWidth), max(a.minHeight, b.minHeight)
	if n.vertical {
		n.minHeight = a.minHeight + 1 + b.minHeight
	} else {
		n.minWidth = a.minWidth + 1 + b.minWidth
	}
	return n
}

func floatingBounds(value any, width, height int) (int, int, int, int) {
	values, _ := value.([]any)
	if len(values) != 4 {
		return 0, 0, width, height
	}
	cell := func(i, extent int) int {
		f, _ := values[i].(float64)
		return int(math.Round(float64(extent) * min(1, max(0, f))))
	}
	x, y := min(width-1, cell(0, width)), min(height-1, cell(1, height))
	cols, rows := max(1, min(width-x, cell(2, width))), max(1, min(height-y, cell(3, height)))
	if cols >= 3 && rows >= 3 {
		return x + 1, y + 1, cols - 2, rows - 2
	}
	return x, y, cols, rows
}

// Account for the divider before rounding, and reserve enough space in each
// subtree for one cell per leaf. Preserve this geometry when zooming.
func (n *layoutCell) place(x, y, width, height int) {
	width, height = max(width, n.minWidth), max(height, n.minHeight)
	n.x, n.y, n.width, n.height = x, y, width, height
	if p := n.pane; p != nil {
		p.X, p.Y, p.Width, p.Height = x, y, width, height
		return
	}
	space, low, high := n.span()-1, n.limitsFirst(), n.limitsLast()
	first := max(low, min(space-high, int(math.Round(n.ratio*float64(space)))))
	if n.vertical {
		n.before.place(x, y, width, first)
		n.after.place(x, y+first+1, width, space-first)
	} else {
		n.before.place(x, y, first, height)
		n.after.place(x+first+1, y, space-first, height)
	}
}

func (n *layoutCell) span() int {
	if n.vertical {
		return n.height
	}
	return n.width
}

func (n *layoutCell) limitsFirst() int {
	if n.vertical {
		return n.before.minHeight
	}
	return n.before.minWidth
}

func (n *layoutCell) limitsLast() int {
	if n.vertical {
		return n.after.minHeight
	}
	return n.after.minWidth
}

func (w *Window) jsonLayouts() bool {
	return w.NewLayouts || w.Session != nil && slices.Contains(strings.Split(w.Session.Fields["client_flags"], ","), "new-layouts")
}
