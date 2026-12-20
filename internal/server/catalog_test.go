package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kitknox/rootplex/internal/layout"
	"github.com/kitknox/rootplex/internal/wire"
)

func TestCatalogAndGuides(t *testing.T) {
	s := newServer(Config{SocketMode: 0600})
	s.initCatalog()
	if len(s.byName) != 111 || len(arr(s.help["methods"])) != 84 {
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
			if path != "/api/help" && !strings.Contains(body, "ROOTPLEX_BLOCK_ID") {
				t.Errorf("%s omitted current window guidance", path)
			}
			for _, content := range []string{"Build complete", "A ratio of 0.5", "UTF-8 byte length"} {
				if !strings.Contains(body, content) {
					t.Errorf("%s omitted %q", path, content)
				}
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

func TestCatalogExamples(t *testing.T) {
	s := newServer(Config{})
	s.initCatalog()
	for name, method := range s.byName {
		notes := arr(method["validation_notes"])
		if len(notes) == 0 {
			t.Errorf("%s lacks validation notes", name)
		}
		for _, value := range notes {
			if note, ok := value.(string); !ok || strings.TrimSpace(note) == "" {
				t.Errorf("%s has invalid validation note %v", name, value)
			}
		}
		if s.isBlockMethod(name) {
			for _, action := range arr(method["actions"]) {
				if str(obj(action), "description") == "" {
					t.Errorf("%s missing action description", name)
				}
			}
			continue
		}
		for field, schema := range map[string]string{"request_example": "input_schema", "response_example": "output_schema"} {
			raw := str(method, field)
			spec := obj(method[schema])
			if raw == "" {
				if field == "request_example" && len(obj(spec["properties"])) != 0 {
					t.Errorf("%s lacks an example request", name)
				}
				if field == "response_example" && spec != nil && name != "block_creator.list" && name != "server.version" {
					t.Errorf("%s lacks an example response", name)
				}
				continue
			}
			var payload M
			if err := json.Unmarshal([]byte(raw), &payload); err != nil || payload == nil {
				t.Errorf("%s invalid %s: %s", name, field, raw)
				continue
			}
			if err := validate(spec, payload, name+"."+field); err != nil {
				t.Error(err)
			}
		}
	}
	for _, action := range s.actions {
		if str(obj(action), "description") == "" {
			t.Errorf("missing block action description for %s", str(obj(action), "name"))
		}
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
	c.conn.revision = Revision
	if _, err := s.call(c, "server.plugin_restart", M{"name": "example.test"}); err == nil {
		t.Fatal("accepted nonlocal restart")
	}
	c.peer = peer(os.Getuid(), os.Getgid(), os.Getpid())
	s.mu.Lock()
	_, err = s.call(c, "server.plugin_restart", M{"name": "example.test"})
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if ev := actionEvent(t, c, "block_creators_changed"); num(ev, "generation") != 2 {
		t.Fatal(ev)
	}
	if ev := actionEvent(t, c, "plugins_changed"); num(ev, "generation") != 2 {
		t.Fatal(ev)
	}
	if list := s.creatorList(31); list["generation"] != nil {
		t.Fatal("old client saw generation")
	}
	if list := s.creatorList(57); list["generation"] != 2 {
		t.Fatal("missing generation")
	}
	// A valid replacement without the original flavor must also be
	// rejected while that flavor exists only in the undo stack.
	win, err := s.call(c, "session.new_window", M{"session_id": "s", "layout": M{"block": M{"flavor": b.Flavor}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.call(c, "block.close", M{"session_id": "s", "block_id": b.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.call(c, "session.close_window", M{"session_id": "s", "window_id": win["window_id"], "undoable_for_secs": float64(60)}); err != nil {
		t.Fatal(err)
	}
	if len(sess.Blocks) != 0 {
		t.Fatal("expected only held blocks")
	}
	update(strings.Replace(body, `"name":"note"`, `"name":"replacement"`, 1))
	if err := s.refreshPlugins(t.Context()); err == nil {
		t.Fatal("replaced a creator needed by undo")
	}
	if _, err = s.call(c, "client.undo_close", M{}); err != nil {
		t.Fatal(err)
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
