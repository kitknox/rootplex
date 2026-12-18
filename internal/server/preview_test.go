package server

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPreviewWatch(t *testing.T) {
	dir := testDir(t)
	sock, stop := startTest(t, dir)
	defer stop()
	x := newWire(t, sock, "")
	create := x.call("session.create", M{"label": "review", "initial_windows": []M{{"layout": M{"block": M{"flavor": termCreator + ".shell", "options": M{"shell": "none", "command": []string{"/bin/cat"}}}}}}})
	sid := str(create, "session_id")
	boot := x.call("session.bootstrap", M{"event_scope": "session", "data_tickets": []M{{"creator_name": termCreator, "data_ref_id": "terminal", "subprotocol": termProto}}})
	bid := str(obj(arr(boot["data_tickets"])[0]), "block_id")
	call := func(op string, args M) {
		x.call(termCreator+"."+op, M{"session_id": sid, "block_id": bid, "args": args})
	}
	path := filepath.Join(dir, "plan.md")
	call("watch_file", M{"watch": "one", "path": path})
	for _, body := range []string{"first", "replacement"} {
		if err := os.WriteFile(path+".new", []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
		for {
			msg := obj(x.read()["payload"])
			event := obj(obj(msg["payload"])["event"])
			p := obj(event["payload"])
			if p["name"] == "file_changed" {
				if p["block_id"] != bid || obj(p["payload"])["watch"] != "one" {
					t.Fatal(p)
				}
				break
			}
		}
	}
	call("unwatch_file", M{"watch": "one"})
}
