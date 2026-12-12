package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestHostDeclarations(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "init.lua")
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	script := `rootplex.host{label="Zulu",endpoint="https://z.example"}
rootplex.host{label="alpha",endpoints={"example.net:7297","unix:///tmp/example.sock"}}
rootplex.host{label="ALPHA",endpoint="unused"}
rootplex.host{label="bad",endpoint=""}
rootplex.host{label="oops",endpoints={"https://example.com?a=b"}}`
	write(conf, script)
	cfg := Config{Dir: dir, ConfigFile: conf}
	s := newServer(cfg)
	s.initCatalog()
	if err := s.reload(); err != nil {
		t.Fatal(err)
	}
	defer func() { s.lua.close() }()
	c := mockApp(t, s, "viewer")
	call := func(method string, a M) M {
		t.Helper()
		out, e := s.call(c, method, a)
		if e != nil {
			t.Fatal(method, e)
		}
		return out
	}
	initial := call("hosts.list", M{})
	hosts := initial["hosts"].([]M)
	if len(hosts) != 2 || hosts[0]["label"] != "alpha" || hosts[0]["source"] != "init.lua:2" || len(initial["diagnostics"].([]M)) != 3 || len(s.lua.diagnostics) != 3 {
		t.Fatal(initial)
	}
	id := str(hosts[0], "id")
	if !hostIDPattern.MatchString(id) {
		t.Fatal(id)
	}
	if _, e := s.call(c, "hosts.put", M{"host": M{"label": "zulu", "endpoints": []any{"example.com"}}}); e == nil || wireError(e)["code"] != "conflict" {
		t.Fatal(e)
	}
	if r := call("hosts.remove", M{}); r["removed"] != false || r["hash"] != initial["hash"] {
		t.Fatal(r)
	}
	input := M{"host": M{"id": id, "label": "Beta", "endpoints": []any{"http://remote:8080"}, "source": "fake", "extra": M{"x": true}}}
	result := call("hosts.put", input)
	stored := obj(result["host"])
	if stored["source"] != nil || stored["updated_at"] == nil || obj(stored["extra"])["x"] != true || result["hash"] == initial["hash"] {
		t.Fatal(result)
	}
	if actionEvent(t, c, "hosts_changed")["hash"] != result["hash"] {
		t.Fatal("event pointed at incorrect version")
	}
	if r := call("hosts.put", input); !reflect.DeepEqual(result, r) || len(c.conn.out) != 0 {
		t.Fatal("retry changed a host", r)
	}
	if r := call("hosts.list", M{}); r["hash"] != result["hash"] {
		t.Fatal(r)
	}
	remove := M{"id": id}
	removed := call("hosts.remove", remove)
	if removed["removed"] != true || actionEvent(t, c, "hosts_changed")["hash"] != removed["hash"] {
		t.Fatal(removed)
	}
	if call("hosts.remove", remove)["removed"] != false || len(c.conn.out) != 0 {
		t.Fatal("remove was not idempotent")
	}
	next := newServer(cfg)
	if err := next.reload(); err != nil {
		t.Fatal(err)
	}
	defer next.lua.close()
	if r, err := next.hostCall("hosts.list", nil); err != nil || r["hash"] != removed["hash"] {
		t.Fatal("restart lost the removal", r, err)
	}
	call("hosts.put", input)
	actionEvent(t, c, "hosts_changed")
	if err := s.reload(); err != nil || len(c.conn.out) != 0 {
		t.Fatal("unexpected reload event", err)
	}
	write(conf, script+"\nrootplex.host{label='gamma',endpoint='third.example'}")
	if err := s.reload(); err != nil {
		t.Fatal(err)
	}
	if actionEvent(t, c, "hosts_changed")["hash"] != call("hosts.list", M{})["hash"] {
		t.Fatal("reload hash mismatch")
	}
	if _, err := s.compile("client", []any{M{"source": `rootplex.host{label="no",endpoint="example.org"}`}}); err == nil {
		t.Fatal("allowed a client to declare a host")
	}
}

func TestHostStoreErrors(t *testing.T) {
	dir := t.TempDir()
	s := newServer(Config{Dir: dir})
	path := filepath.Join(dir, "hosts.json")
	for _, broken := range []string{"no json", "{}", `{"hosts":[{"id":"bad"}]}`, `{"hosts":null}`} {
		if err := os.WriteFile(path, []byte(broken), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.hostCall("hosts.list", nil); err == nil || wireError(err)["code"] != "conflict" || !strings.Contains(err.Error(), "hosts.json") {
			t.Fatal(err)
		}
	}
	legacy := []M{{"id": "host:" + uuid(), "label": "saved", "endpoints": []any{"127.0.0.1:43"}}}
	if err := s.write("hosts.json", legacy); err != nil {
		t.Fatal(err)
	}
	previous, _ := json.Marshal(legacy)
	if r, err := s.hostCall("hosts.list", nil); err != nil || r["hash"] != hash(previous) {
		t.Fatal(r, err)
	}
	for _, h := range []M{
		{"label": "bad", "id": "malformed", "endpoints": []any{"host"}},
		{"label": " trailing ", "endpoints": []any{"localhost"}},
		{"label": "empty", "endpoints": []any{}},
		{"label": "bad", "endpoints": []any{"wss://example.org"}},
		{"label": "bad", "endpoints": []any{"https://user:password@example.org"}},
	} {
		if _, err := s.hostCall("hosts.put", M{"host": h}); err == nil || wireError(err)["code"] != "bad_request" {
			t.Fatal(h, err)
		}
	}
	if _, err := s.hostCall("hosts.put", M{"host": M{"label": "huge", "endpoints": []any{"host"}, "large": strings.Repeat("x", maxMessage)}}); err == nil || wireError(err)["code"] != "too_large" {
		t.Fatal(err)
	}
	if r, err := s.hostCall("hosts.list", nil); err != nil || r["hash"] != hash(previous) {
		t.Fatal("invalid writes changed data")
	}
	if _, err := newServer(Config{}).hostCall("hosts.remove", M{}); err == nil || wireError(err)["code"] != "not_supported" {
		t.Fatal(err)
	}
}
