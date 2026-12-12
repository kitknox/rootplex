package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rootplex/internal/layout"
	"rootplex/internal/wire"
)

func TestCatalogAndGuides(t *testing.T) {
	s := newServer(Config{SocketMode: 0600})
	s.initCatalog()
	if len(s.byName) != 107 || len(arr(s.help["methods"])) != 82 {
		t.Fatal("incomplete API catalog")
	}
	for _, path := range []string{"/api/help", "/llms.txt", "/llms.html"} {
		for _, local := range []bool{true, false} {
			p := peer(os.Getuid(), os.Getgid(), os.Getpid())
			if !local {
				p["path"] = []string{"login-server"}
			}
			req := httptest.NewRequestWithContext(context.WithValue(t.Context(), identity{}, p), "GET", path, nil)
			resp := httptest.NewRecorder()
			s.ServeHTTP(resp, req)
			if resp.Code != 200 {
				t.Fatal(resp.Code)
			}
			body := resp.Body.String()
			for name, m := range s.byName {
				if str(m, "description") == "" {
					t.Errorf("missing description for %s", name)
				}
				if strings.Contains(body, name) != (local || !flag(m, "local")) {
					t.Errorf("%s visibility for %s local=%t", path, name, local)
				}
			}
			if path == "/api/help" && !json.Valid(resp.Body.Bytes()) {
				t.Error("invalid JSON discovery")
			}
		}
	}
	r := httptest.NewRequest("GET", "/api/control", nil)
	r.Header.Set("Sec-WebSocket-Protocol", control+", "+wire.AccountPrefix+"test")
	resp := httptest.NewRecorder()
	if s.accept(resp, r, control) != nil || resp.Code != 400 {
		t.Error("ignored account selector")
	}
	s = newServer(Config{NoFS: true})
	s.initCatalog()
	if s.byCreator[fsCreator] != nil || s.byName[fsCreator+".download_begin"] != nil {
		t.Error("filesystem methods still available")
	}
}

func TestPluginLifecycle(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "example")
	update := func(source string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(source), 0700); err != nil {
			t.Fatal(err)
		}
	}
	const body = `#!/bin/sh
case "$1" in
--describe)
echo '{"name":"example.test","flavors":[{"name":"note"}],"api":{"events":{"set":{"type":"object"}},"methods":{"save":{"description":"Save a note","input_schema":{"type":"object","required":["text"]},"output_schema":{"type":"object","required":["ok"]}}}}}'
;;
--call)
read -r line
case "$line" in
    *'"state":{"saved":true}'*) echo '{"result":{"ok":true,"again":true}}' ;;
    *) echo '{"result":{"ok":true},"state":{"saved":true},"events":[{"name":"set","payload":{}}]}' ;;
esac
;;
esac
`
	update(body)
	s := newServer(Config{BlockDirs: []string{dir}, Dir: t.TempDir()})
	defer s.shutdown()
	if err := s.load(); err != nil {
		t.Fatal(err)
	}
	c := mockApp(t, s, "app")
	c.attached = map[string]string{"s": "now"}
	b := &layout.Block{ID: "b", SessionID: "s", Creator: "example.test", Flavor: "example.test.note", Options: M{}}
	sess := &layout.Session{ID: "s", Blocks: map[string]*layout.Block{"b": b}}
	s.model.Sessions = []*layout.Session{sess}
	if err := s.startBlock(b); err != nil {
		t.Fatal(err)
	}
	call := func(method string, args M) (M, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.blockCall(c, sess, "b", method, M{"method": "save", "args": args})
	}
	if _, err := call("block.method", M{}); err == nil {
		t.Error("accepted malformed plugin arguments")
	}
	r, err := call("block.method", M{"text": "sample"})
	if err != nil || !flag(r, "ok") {
		t.Fatal(r, err)
	}
	ev := actionEvent(t, c, "session_event")
	if str(obj(ev["event"]), "type") != "block_event" {
		t.Fatal(ev)
	}
	update(strings.Replace(body, "Save a note", "Save text from a client", 1))
	if err := s.refreshPlugins(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ev := actionEvent(t, c, "session_event"); str(obj(ev["event"]), "type") != "creator_changed" {
		t.Fatal(ev)
	}
	r, err = call("example.test.save", M{"text": "second"})
	if err != nil || !flag(r, "again") {
		t.Fatal(r, err)
	}
	update("#!/bin/sh\necho '{}'\n")
	if err := s.refreshPlugins(t.Context()); err == nil || s.byCreator[b.Creator] == nil {
		t.Error("replaced active catalog with invalid plugin")
	}
}

func TestPublishedResponses(t *testing.T) {
	sock, stop := startTest(t, testDir(t))
	defer stop()
	x := newWire(t, sock, "")
	catalog := newServer(Config{})
	catalog.initCatalog()
	call := func(method string, args M) M {
		t.Helper()
		result := x.call(method, args)
		if e := validate(obj(catalog.byName[method]["output_schema"]), result, method); e != nil {
			t.Error(e)
		}
		return result
	}
	for _, method := range []string{"server.status", "server.whoami", "server.version", "client.list", "client.keymap", "hosts.list", "block_creator.list", "session.list"} {
		call(method, M{})
	}
	create := call("session.create", M{"label": "test", "initial_windows": []M{{"layout": M{"block": M{"flavor": termCreator + ".shell", "options": M{"shell": "none", "command": []string{"/bin/cat"}}}}}}})
	sid := str(create, "session_id")
	call("session.bootstrap", M{"event_scope": "all"})
	r := call("session.view", M{"session_id": sid})
	bid := str(obj(arr(r["windows"])[0]), "focused_block_id")
	for _, method := range []string{"session.list_clients", "session.list_blocks", "session.attach"} {
		call(method, M{"session_id": sid})
	}
	call("session.describe_block", M{"session_id": sid, "block_id": bid})
	for _, name := range []string{"size", "title", "pwd", "process", "ports", "input_mode", "modes", "program_status", "program_resume_records", "format"} {
		call(termCreator+"."+name, M{"session_id": sid, "block_id": bid, "args": M{}})
	}
}
