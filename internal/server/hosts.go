package server

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// The control loop already holds the server lock across read, merge and
// replace. Keep the user's Lua declarations separate from client edits.
type hostStore struct {
	Hosts   []M      `json:"hosts"`
	Removed []string `json:"removed,omitempty"`
}

var hostIDPattern = regexp.MustCompile(`^host:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func declaredHostID(label string) string {
	b := sha256.Sum256([]byte("rootplex.host\x00" + strings.ToLower(label)))
	b[6] = b[6]&15 | 128
	b[8] = b[8]&63 | 128
	return fmt.Sprintf("host:%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func validEndpoint(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, "\x00\r\n") {
		return false
	}
	if filepath.IsAbs(raw) {
		return true
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	if u.User != nil {
		if _, password := u.User.Password(); password || u.User.Username() == "" {
			return false
		}
	}
	switch u.Scheme {
	case "http", "https":
		return u.Hostname() != ""
	case "unix":
		return u.Host == "" && filepath.IsAbs(u.Path)
	}
	return false
}

func checkHost(h M) error {
	if !hostIDPattern.MatchString(str(h, "id")) {
		return bad("expected a host ID in host:<uuid> form")
	}
	name := str(h, "label")
	if name == "" || name != strings.TrimSpace(name) || utf8.RuneCountInString(name) > 64 {
		return bad("host label must have 1 to 64 characters and no surrounding whitespace")
	}
	endpoints := arr(h["endpoints"])
	if len(endpoints) == 0 {
		return bad("host endpoints must contain at least one address")
	}
	for i, v := range endpoints {
		endpoint, _ := v.(string)
		if !validEndpoint(endpoint) {
			return bad(fmt.Sprintf("invalid address in host endpoints[%d]", i))
		}
	}
	for _, k := range []string{"icon", "host_id", "added_from", "updated_at", "source"} {
		if v, ok := h[k]; ok {
			if _, ok := v.(string); !ok {
				return bad("host " + k + " must be a string")
			}
		}
	}
	return nil
}

func hostWarning(source, reason string) M {
	return M{"severity": "warning", "source": source, "message": reason}
}

func (x *script) declareHost(h M, source string, err error) {
	if err == nil && h == nil {
		err = errors.New("provide a table for the host declaration")
	}
	if err == nil {
		if endpoint, ok := h["endpoint"]; ok {
			if _, both := h["endpoints"]; both {
				err = errors.New("choose either endpoint or endpoints for a host")
			}
			h["endpoints"] = []any{endpoint}
			delete(h, "endpoint")
		}
		if _, ok := h["id"]; !ok {
			h["id"] = declaredHostID(str(h, "label"))
		}
		h["source"] = source
		delete(h, "updated_at")
		if err == nil {
			err = checkHost(h)
		}
	}
	if err != nil {
		x.hostWarnings = append(x.hostWarnings, hostWarning(source, err.Error()))
		return
	}
	x.hosts = append(x.hosts, h)
}

// Always load edits from disk. A malformed file must be reported to the
// caller and left untouched, without preventing the server from starting.
func (s *Server) readHosts() (hostStore, error) {
	state := hostStore{Hosts: []M{}}
	if s.cfg.Dir == "" {
		return state, nil
	}
	name := filepath.Join(s.cfg.Dir, "hosts.json")
	f, err := os.Open(name)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, conflict(err.Error())
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxMessage+1))
	invalid := func(reason string) (hostStore, error) { return hostStore{}, conflict(name + ": " + reason) }
	if err != nil || len(b) > maxMessage {
		return invalid("unable to read a host list within the 1 MiB limit")
	}
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '[' {
		err = json.Unmarshal(b, &state.Hosts) // initial releases used an array
	} else {
		state.Hosts = nil
		err = json.Unmarshal(b, &state)
	}
	if err != nil || state.Hosts == nil {
		return invalid("expected a JSON object containing a hosts array")
	}
	ids, labels := map[string]bool{}, map[string]bool{}
	for _, h := range state.Hosts {
		if err := checkHost(h); err != nil {
			return invalid(err.Error())
		}
		id, label := str(h, "id"), strings.ToLower(str(h, "label"))
		if ids[id] || labels[label] {
			return invalid("duplicate host ID or label")
		}
		ids[id], labels[label] = true, true
		delete(h, "source")
	}
	for _, id := range state.Removed {
		if ids[id] || !hostIDPattern.MatchString(id) {
			return invalid("invalid removed host ID")
		}
		ids[id] = true
	}
	return state, nil
}

func hostConflict(existing M) string {
	source := cmp.Or(str(existing, "source"), "the saved host list")
	return fmt.Sprintf("host label %q is already in use in %s", str(existing, "label"), source)
}

func (state hostStore) visible(x *script) ([]M, []M) {
	items := slices.Clone(state.Hosts)
	var diagnostics []M
	if x != nil {
		diagnostics = slices.Clone(x.hostWarnings)
		hidden := map[string]bool{}
		known, labels := map[string]M{}, map[string]M{}
		for _, id := range state.Removed {
			hidden[id] = true
		}
		for _, h := range items {
			hidden[str(h, "id")] = true
			labels[strings.ToLower(str(h, "label"))] = h
		}
		for _, h := range x.hosts {
			id, label := str(h, "id"), strings.ToLower(str(h, "label"))
			if hidden[id] {
				continue
			}
			if other := labels[label]; other != nil {
				diagnostics = append(diagnostics, hostWarning(str(h, "source"), hostConflict(other)))
				continue
			}
			if other := known[id]; other != nil {
				diagnostics = append(diagnostics, hostWarning(str(h, "source"), "host ID is already declared at "+str(other, "source")))
				continue
			}
			known[id], labels[label] = h, h
			items = append(items, h)
		}
	}
	slices.SortFunc(items, func(a, b M) int {
		n := strings.Compare(strings.ToLower(str(a, "label")), strings.ToLower(str(b, "label")))
		return cmp.Or(n, strings.Compare(str(a, "id"), str(b, "id")))
	})
	return items, diagnostics
}

func hostsHash(list []M) string {
	b, _ := json.Marshal(list)
	return hash(b)
}

func (s *Server) hostCall(method string, a M) (M, error) {
	if method != "hosts.list" && s.cfg.Dir == "" {
		return nil, unsupported("saving hosts requires a state directory")
	}
	state, err := s.readHosts()
	if err != nil {
		return nil, err
	}
	current, warnings := state.visible(s.lua)
	before := hostsHash(current)
	out := M{"hash": before}
	switch method {
	case "hosts.list":
		out["hosts"] = current
		if len(warnings) > 0 {
			out["diagnostics"] = warnings
		}
		return out, nil
	case "hosts.put":
		h := maps.Clone(obj(a["host"]))
		if h == nil {
			return nil, bad("missing host record")
		}
		if _, ok := h["id"]; !ok {
			h["id"] = "host:" + uuid()
		}
		if err := checkHost(h); err != nil {
			return nil, err
		}
		for _, other := range current {
			if other["id"] != h["id"] && strings.EqualFold(str(other, "label"), str(h, "label")) {
				return nil, conflict(hostConflict(other))
			}
		}
		delete(h, "source")
		delete(h, "updated_at")
		pos := slices.IndexFunc(state.Hosts, func(prev M) bool { return prev["id"] == h["id"] })
		if pos >= 0 {
			prev := maps.Clone(state.Hosts[pos])
			delete(prev, "updated_at")
			if reflect.DeepEqual(h, prev) {
				out["host"] = state.Hosts[pos]
				return out, nil
			}
			state.Hosts[pos] = h
		} else {
			state.Hosts = append(state.Hosts, h)
		}
		h["updated_at"] = stamp()
		state.Removed = slices.DeleteFunc(state.Removed, func(id string) bool { return id == h["id"] })
		out["host"] = h
	case "hosts.remove":
		id := str(a, "id")
		if _, ok := a["id"]; ok && !hostIDPattern.MatchString(id) {
			return nil, bad("expected a host ID in host:<uuid> form")
		}
		match := func(h M) bool { return h["id"] == id }
		out["removed"] = slices.ContainsFunc(current, match)
		if out["removed"] == false {
			return out, nil
		}
		state.Hosts = slices.DeleteFunc(state.Hosts, match)
		if s.lua != nil && slices.ContainsFunc(s.lua.hosts, match) {
			state.Removed = append(state.Removed, id)
		}
	}
	data, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	if len(data)+1 > maxMessage {
		return nil, failure("too_large", "host list would exceed 1 MiB", 413)
	}
	if err := s.write("hosts.json", state); err != nil {
		return nil, err
	}
	changed, _ := state.visible(s.lua)
	out["hash"] = hostsHash(changed)
	if before != out["hash"] {
		s.emit("", "hosts_changed", M{"hash": out["hash"]})
	}
	return out, nil
}
