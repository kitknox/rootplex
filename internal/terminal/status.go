package terminal

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"
)

func (t *Terminal) records() []object {
	r := make([]object, 0, len(t.status))
	for _, id := range slices.Sorted(maps.Keys(t.status)) {
		r = append(r, t.record(id))
	}
	return r
}

func (t *Terminal) record(id string) object {
	m := maps.Clone(t.status[id])
	for {
		if app, ok := t.status[id]["app"].(string); ok {
			m["effective_app"] = app
			break
		}
		if id == "" {
			break
		}
		i := strings.LastIndexByte(id, '/')
		id = id[:max(0, i)]
	}
	return m
}

func (t *Terminal) setStatus(id string, m object) {
	if _, exists := t.status[id]; !exists && len(t.status) >= 64 {
		key := slices.MinFunc(slices.Collect(maps.Keys(t.status)), func(a, b string) int {
			return cmp.Compare(t.status[a]["updated_at"].(string), t.status[b]["updated_at"].(string))
		})
		delete(t.status, key)
		t.removed([]string{key}, "evicted")
	}
	m["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	if p := t.reporter(); p != nil {
		m["owner"] = p
	}
	t.status[id] = m
	t.emit("program_status_changed", object{"id": id, "reason": "report", "record": t.record(id)})
}

func (t *Terminal) flushStatusClear() {
	if t.pendingStatusClear {
		t.pendingStatusClear = false
		t.clearStatus("", "clear")
	}
}

func transientStatus(record object) bool {
	return record["state"] == "working" || record["state"] == "blocked"
}

func (t *Terminal) clearStatus(prefix, reason string) {
	var removed []string
	for key, rec := range t.status {
		if (reason == "prompt" || reason == "child_exited") && !transientStatus(rec) {
			continue
		}
		if prefix == "" || key == prefix || strings.HasPrefix(key, prefix+"/") {
			delete(t.status, key)
			removed = append(removed, key)
		}
	}
	t.removed(removed, reason)
}

func (t *Terminal) removed(ids []string, reason string) {
	if len(ids) == 0 {
		return
	}
	slices.Sort(ids)
	t.emit("program_status_removed", object{"ids": ids, "reason": reason})
}
