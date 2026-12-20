// Package layout manages sessions, windows, and their tiled and floating panes.
// The caller serializes access, including all callbacks.
package layout

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/kitknox/rootplex/internal/wire"
)

type obj = map[string]any

// Model.Sessions is the persistent portion of the model. Hooks are synchronous.
// Start can reject an unsupported flavor or invalid options. Close releases a
// running block (including rollback of an unsuccessful multi-block operation).
type Model struct {
	HostID                                       string
	MaxSessions, MaxWindows, MaxPanes, MaxBlocks int
	Sessions                                     []*Session
	Start                                        func(*Block) error
	Close, Owner, Invalidate                     func(*Block)
	SessionClosing                               func(sessionID string)
	Emit                                         func(sessionID, name string, payload obj)
	Clients                                      func() map[string]string
	Attached                                     func(clientID, sessionID string) bool
	Principal                                    func(clientID string) string

	lost    map[string]bool
	history map[string][]focus
	serial  int
	closed  []closure
	retries map[request]response
}

type Session struct {
	ID, Label, DefaultLabel, Active string
	Revision                        int
	Windows                         []*Window
	Blocks                          map[string]*Block
}

type Block struct {
	ID, SessionID, Creator, Flavor, Label, HostID string
	Owner                                         string `json:"-"`
	Options                                       obj
	PluginState                                   obj `json:",omitempty"`
	claims                                        []claim
	restoreOwner                                  string
}

type Window struct {
	ID, Label, Focused, Zoomed, TiledZoomed string
	Layers                                  []*Layer
}

type Layer struct {
	// Only a newly opened simulator float may consume a display hint.
	simulatorBlock    string
	simulatorAspect   float64
	ID, Kind, Focused string
	Bounds            Rect
	Minimized         bool
	Root              *Node
}

type Rect [4]float64

// A leaf's ID is its block ID. An interior node's ID identifies the split.
type Node struct {
	ID            string
	Direction     string
	Ratio         float64
	Before, After *Node
}

type Error struct {
	Code, Message string
	Status        int
}

func (e *Error) Error() string { return e.Message }

func invalid(msg string) *Error { return &Error{"bad_request", msg, 400} }

func missing(kind string) *Error {
	code := "not_found"
	if kind == "session" {
		code = "session_not_found"
	}
	return &Error{code, "No matching " + kind + " is available", 404}
}

func conflict(msg string) *Error { return &Error{"conflict", msg, 409} }

func over(limit, n int) bool { return limit > 0 && n > limit }

func id(kind string) string {
	var b [16]byte
	rand.Read(b[:])
	var t [8]byte
	binary.BigEndian.PutUint64(t[:], uint64(time.Now().UnixMilli()))
	copy(b[:6], t[2:])
	b[6] = 0x70 | b[6]&15
	b[8] = 0x80 | b[8]&63
	return fmt.Sprintf("%s:%x-%x-%x-%x-%x", kind, b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func short(id string, n int) string { return id[max(0, len(id)-n):] }

func str(a obj, k string) string { v, _ := a[k].(string); return v }

func flag(a obj, k string, d bool) bool {
	v, ok := a[k].(bool)
	if !ok {
		return d
	}
	return v
}

func object(v any) obj { m, _ := v.(obj); return m }

func put(a obj, k, v string) {
	if v != "" {
		a[k] = v
	}
}

func list(v any) ([]string, error) {
	switch x := v.(type) {
	case []string:
		return x, nil
	case nil:
		return nil, nil
	case []any:
		out := make([]string, len(x))
		for i, y := range x {
			s, ok := y.(string)
			if !ok {
				return nil, invalid("Every item in the list must be text")
			}
			out[i] = s
		}
		return out, nil
	}
	return nil, invalid("expected a list")
}

func number(v any) float64 {
	switch x := v.(type) {
	case int:
		return float64(x)
	case float64:
		return x
	case json.Number:
		f, _ := x.Float64()
		return f
	}
	return -1
}

func label(a obj, key, fallback string) (string, error) {
	if a[key] == nil {
		return fallback, nil
	}
	v, ok := a[key].(string)
	v = strings.TrimSpace(v)
	if !ok || utf8.RuneCountInString(v) > 128 || strings.IndexFunc(v, unicode.IsControl) >= 0 {
		return "", invalid("invalid " + key)
	}
	if v == "" {
		return fallback, nil
	}
	return v, nil
}

func (m *Model) principal(client string) string {
	if m.Principal != nil {
		return m.Principal(client)
	}
	return client
}

func (m *Model) emit(sid, name string, payload obj) {
	if m.Emit != nil {
		m.Emit(sid, name, payload)
	}
}

func (m *Model) changed(s *Session) {
	s.Revision++
	m.emit(s.ID, "session_view_changed", obj{"revision": s.Revision})
}

func (m *Model) List() []obj {
	out := make([]obj, len(m.Sessions))
	for i, s := range m.Sessions {
		out[i] = s.Summary()
	}
	return out
}

func (s *Session) Summary() obj { return obj{"session_id": s.ID, "label": s.Label} }

func (m *Model) Session(id string) *Session {
	for _, s := range m.Sessions {
		if s.ID == id {
			return s
		}
	}
	return nil
}

func (m *Model) Block(sid, bid string) *Block {
	if s := m.Session(sid); s != nil {
		return s.Blocks[bid]
	}
	return nil
}

func (s *Session) Window(id string) *Window {
	if id == "" {
		id = s.Active
	}
	for _, w := range s.Windows {
		if w.ID == id {
			return w
		}
	}
	return nil
}

func (s *Session) WindowID(bid string) string {
	if w, _ := s.find(bid); w != nil {
		return w.ID
	}
	return ""
}

// BlockLayer returns the layer containing a block, or nil for detached blocks.
func (s *Session) BlockLayer(id string) *Layer { _, l := s.find(id); return l }

func (s *Session) find(id string) (*Window, *Layer) {
	for _, w := range s.Windows {
		for _, l := range w.Layers {
			if l.Root.find(id) != nil {
				return w, l
			}
		}
	}
	return nil, nil
}

func (s *Session) layer(id string) (*Window, *Layer) {
	for _, w := range s.Windows {
		for _, l := range w.Layers {
			if l.ID == id {
				return w, l
			}
		}
	}
	return nil, nil
}

func (n *Node) find(id string) *Node {
	if n == nil || n.ID == id {
		return n
	}
	if v := n.Before.find(id); v != nil {
		return v
	}
	return n.After.find(id)
}

func (n *Node) first() string {
	if n == nil {
		return ""
	}
	for n.Before != nil {
		n = n.Before
	}
	return n.ID
}

func (n *Node) walk(fn func(*Node)) {
	if n == nil {
		return
	}
	fn(n)
	n.Before.walk(fn)
	n.After.walk(fn)
}

func (n *Node) blocks() []string {
	var ids []string
	n.walk(func(t *Node) {
		if t.Before == nil {
			ids = append(ids, t.ID)
		}
	})
	return ids
}

func (w *Window) blocks() []string {
	var ids []string
	for _, l := range w.Layers {
		ids = append(ids, l.Root.blocks()...)
	}
	return ids
}

func (s *Session) ids() []string { return slices.Sorted(maps.Keys(s.Blocks)) }

func (b *Block) View() obj {
	r := obj{"block_id": b.ID, "label": b.Label, "flavor": b.Flavor, "creator_name": b.Creator}
	put(r, "owner", b.Owner)
	put(r, "host_id", b.HostID)
	if b.Creator == wire.Terminal {
		r["ui"] = []string{"terminal"}
		r["drop"] = []string{"file", "directory"}
	}
	return r
}

func (b *Block) lifecycle(reason string) obj {
	fields := b.View()
	delete(fields, "owner")
	delete(fields, "host_id")
	if reason != "" {
		fields["reason"] = reason
		delete(fields, "ui")
		delete(fields, "drop")
	}
	return fields
}

func (s *Session) listBlocks() obj {
	blocks := make([]obj, 0, len(s.Blocks))
	for _, id := range s.ids() {
		b := s.Blocks[id].View()
		b["placement"] = "detached"
		if wid := s.WindowID(id); wid != "" {
			b["placement"] = "placed"
			b["window_id"] = wid
			b["layer_id"] = s.BlockLayer(id).ID
		}
		blocks = append(blocks, b)
	}
	return obj{"blocks": blocks}
}

func (s *Session) ExpectSimulatorDisplay(layerID string) {
	if _, l := s.layer(layerID); l != nil && l.Kind == "floating" && l.Root.Before == nil {
		l.simulatorBlock = l.Root.ID
	}
}

func (m *Model) SetSimulatorAspect(sid, bid string, aspect float64) {
	s := m.Session(sid)
	if s == nil || bid == "" || !(aspect > 0 && aspect <= 65535) {
		return
	}
	l := s.BlockLayer(bid)
	if l == nil || l.simulatorBlock != bid || l.Root.ID != bid || l.simulatorAspect != 0 {
		return
	}
	l.simulatorAspect = aspect
	m.changed(s)
}

func (s *Session) View() obj {
	view := s.Summary()
	view["revision"] = s.Revision
	put(view, "active_window_id", s.Active)
	windows := make([]obj, 0, len(s.Windows))
	for _, w := range s.Windows {
		win := obj{"window_id": w.ID, "label": w.Label}
		put(win, "focused_block_id", w.Focused)
		put(win, "tiled_zoomed_block_id", w.TiledZoomed)
		put(win, "zoomed_block_id", w.Zoomed)
		layers := make([]obj, 0, len(w.Layers))
		for _, l := range w.Layers {
			blocks := []obj{}
			for _, id := range l.Root.blocks() {
				blocks = append(blocks, s.Blocks[id].View())
			}
			layer := obj{"kind": l.Kind, "layer_id": l.ID, "bounds": l.Bounds, "layout": l.Root.view(l.Bounds), "blocks": blocks}
			if l.simulatorAspect > 0 && l.Root.ID == l.simulatorBlock {
				layer["simulator_aspect"] = l.simulatorAspect
			}
			if l.Minimized {
				layer["state"] = "minimized"
			}
			layers = append(layers, layer)
		}
		win["layers"] = layers
		windows = append(windows, win)
	}
	if len(windows) > 0 {
		view["windows"] = windows
	}
	return view
}

func (n *Node) divide(r Rect) (Rect, Rect) {
	axis := 0
	if n.Direction == "vertical" {
		axis = 1
	}
	a, b := r, r
	a[axis+2] *= n.Ratio
	b[axis+2] -= a[axis+2]
	b[axis] += a[axis+2]
	return a, b
}

func (n *Node) view(r Rect) obj {
	if n == nil {
		return nil
	}
	if n.Before == nil {
		return obj{"block_id": n.ID, "rect": r}
	}
	a, b := n.divide(r)
	return obj{"rect": r, "split": obj{"split_id": n.ID, "direction": n.Direction, "ratio": n.Ratio, "before": n.Before.view(a), "after": n.After.view(b)}}
}

func bounds(v any) (Rect, error) {
	var r Rect
	if o := object(v); o != nil {
		v = []any{o["x"], o["y"], o["w"], o["h"]}
	}
	switch x := v.(type) {
	case []any:
		if len(x) == 4 {
			for i, val := range x {
				r[i] = number(val)
			}
		}
	case []float64:
		if len(x) == 4 {
			copy(r[:], x)
		}
	case Rect:
		r = x
	}
	if r[0] < 0 || r[1] < 0 || r[2] <= 0 || r[3] <= 0 || r[0]+r[2] > 1.00000001 || r[1]+r[3] > 1.00000001 {
		return Rect{}, invalid("bounds must fit inside the window")
	}
	return r, nil
}

func split(a obj, requireSide bool) (*Node, error) {
	direction, side := str(a, "direction"), str(a, "side")
	if direction != "horizontal" && direction != "vertical" {
		return nil, invalid("invalid direction")
	}
	if requireSide && side != "before" && side != "after" {
		return nil, invalid("invalid side")
	}
	ratio := 0.5
	if v, ok := a["ratio"]; ok {
		ratio = number(v)
		if ratio == 0 {
			ratio = .5
		}
	}
	if !(ratio > 0 && ratio < 1) {
		return nil, invalid("ratio must be between zero and one")
	}
	return &Node{ID: id("split"), Direction: direction, Ratio: ratio}, nil
}

func (n *Node) insert(divider, other *Node, side string) {
	prev := *n
	divider.Before, divider.After = &prev, other
	if side == "before" {
		divider.Before, divider.After = other, &prev
	}
	*n = *divider
}

func (n *Node) detach(id string) (root *Node, removed string) {
	if n == nil || n.ID == id {
		return nil, ""
	}
	if n.Before == nil {
		return n, ""
	}
	if n.Before.ID == id {
		return n.After, n.ID
	}
	if n.After.ID == id {
		return n.Before, n.ID
	}
	n.Before, removed = n.Before.detach(id)
	if removed == "" {
		n.After, removed = n.After.detach(id)
	}
	return n, removed
}

func (n *Node) border(before, after string) *Node {
	if n == nil || n.Before == nil {
		return nil
	}
	if n.Before.find(before) != nil {
		if n.After.find(after) != nil {
			return n
		}
		return n.Before.border(before, after)
	}
	return n.After.border(before, after)
}

func newBlock(sid, host string, a obj) (*Block, error) {
	if a["host"] != nil {
		return nil, &Error{Code: "not_supported", Message: "remote block hosting is unavailable", Status: 400}
	}
	flavor := str(a, "flavor")
	idx := strings.LastIndexByte(flavor, '.')
	if idx <= 0 || idx == len(flavor)-1 {
		return nil, invalid("invalid block flavor")
	}
	name, e := label(a, "label", flavor[idx+1:])
	if e != nil {
		return nil, e
	}
	opts := object(a["options"])
	if opts == nil {
		if a["options"] != nil {
			return nil, invalid("expected block options object")
		}
		opts = obj{}
	}
	return &Block{ID: id("block"), SessionID: sid, HostID: host, Creator: flavor[:idx], Flavor: flavor, Label: name, Options: opts}, nil
}
