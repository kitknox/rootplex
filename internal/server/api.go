// Package server implements the revision 57 control and data protocols.
package server

import (
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/kitknox/rootplex/internal/layout"
	"github.com/kitknox/rootplex/internal/terminal"
	"github.com/kitknox/rootplex/internal/wire"
)

const (
	Revision    = wire.Revision
	Version     = wire.Version
	control     = wire.Control
	termProto   = wire.TerminalStream
	byteProto   = wire.ByteStream
	termCreator = wire.Terminal
	fsCreator   = wire.Files
	maxMessage  = 1 << 20
)

type M = map[string]any

func str(a M, k string) string { v, _ := a[k].(string); return v }
func flag(a M, k string) bool  { v, _ := a[k].(bool); return v }
func num(a M, k string) int    { v, _ := a[k].(float64); return int(v) }
func obj(v any) M              { o, _ := v.(M); return o }
func arr(v any) []any          { a, _ := v.([]any); return a }
func stamp() string            { return time.Now().UTC().Format(time.RFC3339Nano) }
func token() string {
	var t [16]byte
	rand.Read(t[:])
	return base64.RawURLEncoding.EncodeToString(t[:])
}

func uuid() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func hash(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
func failure(code, msg string, status int) error {
	return &layout.Error{Code: code, Message: msg, Status: status}
}

func missing(what string) error {
	return failure("not_found", "Unable to locate the requested "+what, 404)
}

func bad(msg string) error         { return failure("bad_request", msg, 400) }
func conflict(msg string) error    { return failure("conflict", msg, 409) }
func unsupported(msg string) error { return failure("not_supported", msg, 400) }
func unknown(name string) error    { return failure("method_not_found", "No API method named "+name, 404) }
func wireError(err error) M {
	if errors.Is(err, terminal.ErrNotFound) {
		err = missing("terminal data")
	}
	if errors.Is(err, terminal.ErrTooLarge) {
		err = failure("too_large", err.Error(), 413)
	}
	var e *layout.Error
	if errors.As(err, &e) {
		return M{"code": e.Code, "message": e.Message, "status": e.Status}
	}
	return M{"code": "bad_request", "message": err.Error(), "status": 400}
}

// Only the wire shapes are needed for discovery and argument validation.
//
//go:embed api.json
var schema []byte

//go:embed creators.json
var flavors []byte

type catalog struct {
	generation        int
	plugins           map[string]string
	fingerprint       string
	help, creators    M
	byName, byCreator map[string]M
	actions           []any
}

func (s *Server) initCatalog() {
	s.byName = map[string]M{}
	s.byCreator = map[string]M{}
	if json.Unmarshal(schema, &s.help) != nil || json.Unmarshal(flavors, &s.creators) != nil {
		panic("bad embedded schema")
	}
	examples := controlExamples()
	for _, v := range arr(s.help["methods"]) {
		o := obj(v)
		name := str(o, "name")
		s.byName[name] = o
		o["invoke"] = M{"method": name}
		o["description"] = summaries[name]
		examples[name].apply(o)
	}
	for _, v := range arr(s.creators["creators"]) {
		c := obj(v)
		c["host_id"] = s.host
		c["description"] = map[string]string{"terminal": "Manage programs on a virtual terminal.", "fs": "Send and receive local directory trees.", "tunnel": "Relay streams between network endpoints.", "onboarding": "Track the active setup page."}[str(c, "name")]
		c["name"] = wire.CreatorPrefix + str(c, "name")
		for _, v := range arr(c["flavors"]) {
			f := obj(v)
			if c["name"] == termCreator {
				f["ui"] = []string{"terminal"}
				f["drop"] = []string{"file", "directory"}
			}
			f["description"] = c["description"]
			f["flavor"] = str(c, "name") + "." + str(f, "name")
		}
		s.byCreator[str(c, "name")] = c
	}
	for _, v := range arr(s.help["block_types"]) {
		b := obj(v)
		name := wire.CreatorPrefix + str(b, "creator")
		b["creator"] = name
		names := []any{}
		for _, v := range arr(s.byCreator[name]["flavors"]) {
			names = append(names, obj(v)["flavor"])
		}
		b["flavors"] = names
		methods := M{}
		for _, item := range arr(b["methods"]) {
			m := obj(item)
			short := str(m, "name")
			full := name + "." + short
			m["invoke"] = M{"method": full}
			m["description"] = summaries[short]
			if note := blockNotes[full]; note != "" {
				m["validation_notes"] = []any{note}
			}
			methods[short] = M{"input_schema": m["args_schema"], "output_schema": m["output_schema"], "description": summaries[short]}
			action := M{"kind": "block", "name": full, "args": m["args_schema"], "description": m["description"]}
			if choices := arr(m["actions"]); len(choices) > 0 {
				for _, choice := range choices {
					if str(obj(choice), "description") == "" {
						obj(choice)["description"] = m["description"]
					}
				}
				action = maps.Clone(obj(choices[0]))
				action["name"] = full
				action["kind"] = "block"
				obj(methods[short])["actions"] = choices
			}
			s.actions = append(s.actions, action)
			s.byName[full] = m
		}
		obj(s.byCreator[name]["api"])["methods"] = methods
	}
	if s.cfg.NoFS {
		delete(s.byCreator, fsCreator)
		maps.DeleteFunc(s.byName, func(name string, _ M) bool { return strings.HasPrefix(name, fsCreator+".") })
		for _, p := range []struct {
			o    M
			k, f string
		}{{s.creators, "creators", "name"}, {s.help, "block_types", "creator"}} {
			p.o[p.k] = slices.DeleteFunc(arr(p.o[p.k]), func(v any) bool { return str(obj(v), p.f) == fsCreator })
		}
		s.actions = slices.DeleteFunc(s.actions, func(v any) bool { return strings.HasPrefix(str(obj(v), "name"), fsCreator+".") })
	}
}

func (s *Server) isBlockMethod(name string) bool {
	i := strings.LastIndexByte(name, '.')
	return i > 0 && s.byCreator[name[:i]] != nil
}

// Session discovery is scoped to the attached session and its blocks.
// Server-wide operations such as transferring a window are excluded.
var sessionMethods = []string{
	"block_creator.list", "session.view", "session.list_blocks", "session.describe_block",
	"session.new_block", "session.detach_block", "session.list_clients", "session.own_block",
	"session.disown_block", "session.set_label", "session.set_window_label", "session.set_block_label",
	"session.new_window", "session.new_layer", "session.float_block", "session.resize_layer",
	"session.set_layer_state", "session.raise_layer", "session.lower_layer", "session.close_layer",
	"session.close_window", "session.move_window", "session.new_split", "session.focus_block",
	"session.zoom_block", "session.move_block", "session.swap_blocks", "session.focus_direction",
	"session.focus_next_pane", "session.focus_previous_pane", "session.focus_next_window",
	"session.focus_previous_window", "session.focus_window", "session.resize_pane", "block.method",
}

func (s *Server) discovery(local, session bool) M {
	h := maps.Clone(s.help)
	if session {
		methods := make([]any, 0, len(sessionMethods))
		for _, name := range sessionMethods {
			if v := s.byName[name]; v != nil && (local || !flag(v, "local")) {
				methods = append(methods, v)
			}
		}
		h["methods"] = methods
		return h
	}
	methods := []any{}
	for _, v := range arr(h["methods"]) {
		if !local && flag(obj(v), "local") {
			continue
		}
		methods = append(methods, v)
	}
	h["methods"] = methods
	return h
}

func validate(spec M, value any, path string) error {
	if spec == nil {
		return nil
	}
	if fixed, ok := spec["const"]; ok && !reflect.DeepEqual(fixed, value) {
		return bad(path + " does not match the required value")
	}
	if value == nil && slices.Contains(arr(spec["type"]), any("null")) {
		return nil
	}
	if choices := arr(spec["anyOf"]); len(choices) > 0 {
		for _, choice := range choices {
			if validate(obj(choice), value, path) == nil {
				return nil
			}
		}
		return bad(path + " does not match any permitted shape")
	}
	want := spec["type"]
	if want == nil {
		return nil
	}
	matches := func(t string) bool { return want == t || slices.Contains(arr(want), any(t)) }
	switch x := value.(type) {
	case nil:
		if matches("null") {
			return nil
		}
	case string:
		if matches("string") {
			if choices := arr(spec["enum"]); choices != nil && !slices.Contains(choices, value) {
				return bad(path + " has an invalid value")
			}
			return nil
		}
	case bool:
		if matches("boolean") {
			return nil
		}
	case float64:
		if matches("number") || matches("integer") && math.Trunc(x) == x {
			if v, ok := spec["minimum"].(float64); ok && x < v {
				return bad(path + " too small")
			}
			if v, ok := spec["maximum"].(float64); ok && x > v {
				return bad(path + " too large")
			}
			return nil
		}
	case []any:
		if matches("array") {
			if l := num(spec, "maxItems"); l > 0 && len(x) > l || len(x) < num(spec, "minItems") {
				return bad(path + " invalid length")
			}
			for _, v := range x {
				if e := validate(obj(spec["items"]), v, path+"[]"); e != nil {
					return e
				}
			}
			return nil
		}
	case M:
		if matches("object") {
			props := obj(spec["properties"])
			for _, k := range arr(spec["required"]) {
				field, valid := k.(string)
				if !valid {
					return bad(path + " has an invalid schema")
				}
				if _, ok := x[field]; !ok {
					return bad(path + "." + field + " is required")
				}
			}
			for k, v := range x {
				p, ok := props[k]
				if !ok && spec["additionalProperties"] == false {
					return bad(path + "." + k + " is unknown")
				}
				if !ok {
					p = spec["additionalProperties"]
				}
				if e := validate(obj(p), v, path+"."+k); e != nil {
					return e
				}
			}
			return nil
		}
	}
	return bad(fmt.Sprintf("%s must be %v", path, want))
}

// Never strip fields from the shared discovery catalog.
func (s *Server) creatorList(rev int) M {
	result := maps.Clone(s.creators)
	if rev >= 44 && s.catalog.generation > 0 {
		result["generation"] = s.catalog.generation
	}
	if rev >= 49 {
		return result
	}
	creators := slices.Clone(arr(result["creators"]))
	for i, v := range creators {
		c := maps.Clone(obj(v))
		creators[i] = c
		if rev < 44 {
			delete(c, "plugin")
		}
		flavors := slices.Clone(arr(c["flavors"]))
		for j, f := range flavors {
			m := maps.Clone(obj(f))
			flavors[j] = m
			legacyBlock(rev, m)
		}
		c["flavors"] = flavors
	}
	result["creators"] = creators
	return result
}
