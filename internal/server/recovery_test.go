package server

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kitknox/rootplex/internal/wire"
)

func TestRecoverWithUnavailableListener(t *testing.T) {
	dir := testDir(t)
	path := filepath.Join(dir, "forward")
	socket, stop := startTest(t, dir)
	defer func() { stop() }()
	c := newWire(t, socket, "")
	sid := str(c.call("session.create", M{"label": "saved"}), "session_id")
	args := M{"session_id": sid}
	c.call("session.attach", args)
	bid := str(c.call("session.new_block", M{"session_id": sid, "flavor": wire.Files + ".fs", "options": M{"working_dir": dir}}), "block_id")
	c.call("session.new_block", M{"session_id": sid, "flavor": wire.Tunnel + ".listen", "options": M{"path": path}})
	before := num(c.call("session.view", args), "revision")
	c.ctl.Close(1000, "")
	stop()
	stop = func() {}
	if err := os.WriteFile(path, []byte("occupied"), 0600); err != nil {
		t.Fatal(err)
	}
	socket, stop = startTest(t, dir)
	c = newWire(t, socket, "")
	view := obj(c.call("session.attach", args)["view"])
	if num(view, "revision") <= before {
		t.Fatalf("stale restored revision: %v", view)
	}
	blocks := arr(c.call("session.list_blocks", args)["blocks"])
	if len(blocks) != 1 || obj(blocks[0])["block_id"] != bid {
		t.Fatalf("unexpected restored blocks: %v", blocks)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "occupied" {
		t.Fatal("replacement file changed", err)
	}
}
