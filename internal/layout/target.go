package layout

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

type target struct {
	kind, id, label, sid, wid, lid, where string
	ordinal                               int
}

func (t target) view() obj {
	v := obj{"kind": t.kind, "label": t.label, t.kind + "_id": t.id}
	put(v, "session_id", t.sid)
	put(v, "window_id", t.wid)
	put(v, "layer_id", t.lid)
	put(v, "where", t.where)
	if t.ordinal > 0 {
		v["ordinal"] = t.ordinal
	}
	return v
}

func (m *Model) candidates(kind string, session *Session, window *Window) []target {
	var out []target
	switch kind {
	case "client":
		if m.Clients != nil {
			clients := m.Clients()
			for _, id := range slices.Sorted(maps.Keys(clients)) {
				if session != nil && m.Attached != nil && !m.Attached(id, session.ID) {
					continue
				}
				out = append(out, target{kind: kind, id: id, label: clients[id]})
			}
		}
	case "session":
		for _, s := range m.Sessions {
			out = append(out, target{kind: kind, id: s.ID, sid: s.ID, label: s.Label})
		}
	default:
		multi := session == nil && len(m.Sessions) > 1
		for _, s := range m.Sessions {
			if session != nil && session != s {
				continue
			}
			for i, w := range s.Windows {
				if window != nil && window != w {
					continue
				}
				if kind == "window" {
					t := target{kind: kind, id: w.ID, sid: s.ID, wid: w.ID, label: w.Label, ordinal: i + 1}
					if multi {
						t.where = "in " + s.Label
					}
					out = append(out, t)
				} else {
					where := fmt.Sprintf("window %d", i+1)
					if multi {
						where += " of " + s.Label
					}
					for _, id := range w.blocks() {
						out = append(out, target{kind: kind, id: id, sid: s.ID, wid: w.ID, lid: s.BlockLayer(id).ID, label: s.Blocks[id].Label, where: where})
					}
				}
			}
			if kind == "block" && window == nil {
				for _, id := range s.ids() {
					if s.WindowID(id) != "" {
						continue
					}
					where := "detached"
					if multi {
						where += " in " + s.Label
					}
					out = append(out, target{kind: kind, id: id, sid: s.ID, label: s.Blocks[id].Label, where: where})
				}
			}
		}
	}
	return out
}

func (m *Model) matches(all []target, q string, sessionFromBlock bool) []target {
	var names, positions, suffix []target
	kind, _, hasColon := strings.Cut(q, ":")
	fullID := hasColon && slices.Contains([]string{"session", "block", "window", "client"}, kind)
	hex := strings.ToLower(q)
	isSuffix := len(q) >= 4 && len(q) <= 32 && strings.Trim(hex, "0123456789abcdef") == ""
	for _, t := range all {
		if q == t.id || t.kind == "session" && sessionFromBlock && m.Block(t.sid, q) != nil {
			return []target{t}
		}
		if fullID {
			continue
		}
		if t.ordinal != 0 && q == strconv.Itoa(t.ordinal) {
			positions = append(positions, t)
		}
		if strings.EqualFold(q, t.label) {
			names = append(names, t)
		}
		if isSuffix && strings.HasSuffix(strings.ReplaceAll(t.id, "-", ""), hex) {
			suffix = append(suffix, t)
		}
	}
	if len(names) > 0 {
		return names
	}
	if len(positions) > 0 {
		return positions
	}
	return suffix
}

func result(q string, matches []target, reason string) obj {
	r := obj{"query": q}
	switch len(matches) {
	case 0:
		r["status"] = "not_found"
		put(r, "reason", reason)
	case 1:
		r["status"] = "resolved"
		r["target"] = matches[0].view()
	default:
		r["status"] = "ambiguous"
		candidates := make([]obj, len(matches))
		for i, t := range matches {
			candidates[i] = t.view()
		}
		r["candidates"] = candidates
	}
	return r
}

func complete(all []target, prefix string) []obj {
	var result []obj
	for _, form := range []string{"label", "ordinal", "id"} {
		var group []obj
		for _, t := range all {
			val := t.label
			switch form {
			case "id":
				val = short(t.id, 6)
			case "ordinal":
				if t.ordinal == 0 {
					continue
				}
				val = strconv.Itoa(t.ordinal)
			}
			if val != "" && strings.HasPrefix(strings.ToLower(val), strings.ToLower(prefix)) {
				group = append(group, obj{"value": val, "form": form, "target": t.view()})
			}
		}
		slices.SortStableFunc(group, func(a, b obj) int {
			return cmp.Compare(strings.ToLower(str(a, "value")), strings.ToLower(str(b, "value")))
		})
		result = append(result, group...)
	}
	return result
}

func (m *Model) targets(method string, a obj) (obj, error) {
	kinds, err := list(a["kinds"])
	if err != nil || len(kinds) == 0 {
		return nil, invalid("expected target kinds")
	}
	seen := map[string]bool{}
	for _, kind := range kinds {
		if seen[kind] {
			return nil, invalid("duplicate kind")
		}
		seen[kind] = true
		switch kind {
		case "session", "window", "block":
		case "client":
			if len(kinds) != 1 {
				return nil, invalid("client must be the only kind")
			}
		default:
			return nil, invalid("invalid kind")
		}
	}
	context, scope := object(a["context"]), object(a["scope"])
	for _, v := range []string{str(scope, "session"), str(scope, "window"), str(a, "prefix")} {
		if strings.ContainsFunc(v, unicode.IsControl) {
			return nil, invalid("Target selectors cannot contain control characters")
		}
	}
	if seen["session"] && scope != nil {
		return nil, invalid("cannot scope a session query")
	}
	if str(scope, "window") != "" && (!seen["block"] || len(kinds) != 1) {
		return nil, invalid("only blocks accept a window scope")
	}
	session := m.Session(str(context, "session_id"))
	caller := str(context, "block_id")
	for _, s := range m.Sessions {
		if s.Blocks[caller] != nil {
			session = s
			break
		}
	}
	if session == nil && len(m.Sessions) == 1 {
		session = m.Sessions[0]
	}
	if seen["client"] {
		session = nil
	}
	var window *Window
	var scopeError string
	var scopeMatches []target
	if q := str(scope, "session"); q != "" {
		scopeMatches = m.matches(m.candidates("session", nil, nil), q, true)
		if len(scopeMatches) != 1 {
			scopeError = "session scope did not resolve"
		} else {
			session = m.Session(scopeMatches[0].sid)
		}
	}
	if q := str(scope, "window"); q != "" && scopeError == "" {
		scopeMatches = m.matches(m.candidates("window", session, nil), q, false)
		if len(scopeMatches) != 1 {
			scopeError = "window scope did not resolve"
		} else {
			session = m.Session(scopeMatches[0].sid)
			window = session.Window(scopeMatches[0].wid)
		}
	}
	var all []target
	completions := []obj{}
	if scopeError == "" {
		for _, kind := range kinds {
			items := m.candidates(kind, session, window)
			if method == "target.complete" {
				completions = append(completions, complete(items, str(a, "prefix"))...)
			}
			all = append(all, items...)
		}
	}
	if method == "target.complete" {
		return obj{"completions": completions}, nil
	}
	queries, err := list(a["queries"])
	if err != nil || len(queries) == 0 {
		return nil, invalid("expected queries")
	}
	results := make([]obj, 0, len(queries))
	for _, q := range queries {
		if strings.ContainsFunc(q, unicode.IsControl) {
			return nil, invalid("Target names cannot contain control characters")
		}
		if scopeError != "" {
			results = append(results, result(q, scopeMatches, scopeError))
			continue
		}
		if strings.TrimSpace(q) != "" {
			matches := m.matches(all, q, !seen["block"])
			results = append(results, result(q, matches, "no "+strings.Join(kinds, " or ")+" matched"))
			continue
		}
		if session == nil && !seen["client"] {
			r := result(q, m.candidates("session", nil, nil), "No sessions are running")
			if len(m.Sessions) > 1 {
				r["reason"] = "Select a session to narrow the search"
			}
			results = append(results, r)
			continue
		}
		defaults := map[string]string{"client": str(context, "client_id")}
		if session != nil {
			defaults["session"] = session.ID
			w := window
			if w == nil {
				w = session.Window(session.WindowID(caller))
			}
			if w != nil {
				defaults["window"] = w.ID
				defaults["block"] = w.Focused
			}
			if session.Blocks[caller] != nil && window == nil {
				defaults["block"] = caller
			}
		}
		var matches []target
		for _, kind := range []string{"block", "window", "session", "client"} {
			if !seen[kind] {
				continue
			}
			for _, t := range all {
				if t.kind == kind && t.id == defaults[kind] {
					matches = []target{t}
					break
				}
			}
			break
		}
		results = append(results, result(q, matches, "Choose a target explicitly"))
	}
	return obj{"results": results}, nil
}
