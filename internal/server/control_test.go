package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	ws "github.com/coder/websocket"
)

type testWire struct {
	t       *testing.T
	ctx     context.Context
	socket  string
	ctl     *ws.Conn
	welcome M
	i       int
}

func startTest(t *testing.T, dir string) (string, func()) {
	t.Helper()
	sock := filepath.Join(dir, "s")
	ctx, cancel := context.WithCancel(context.Background())
	exited := make(chan error, 1)
	go func() {
		exited <- Run(ctx, Config{Endpoints: []string{sock}, Dir: dir, RexSocket: filepath.Join(dir, "rex.sock"), SocketMode: 0600, Restore: true})
	}()
	for range 300 {
		select {
		case e := <-exited:
			t.Fatalf("server start: %v", e)
		default:
		}
		if _, e := os.Stat(sock); e == nil {
			break
		}
		time.Sleep(time.Millisecond * 10)
	}
	stop := func() {
		cancel()
		select {
		case e := <-exited:
			if e != nil {
				t.Error(e)
			}
		case <-time.After(4 * time.Second):
			t.Error("shutdown stalled")
		}
	}
	return sock, stop
}

func (x *testWire) dial(proto, path string) *ws.Conn {
	t := x.t
	t.Helper()
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", x.socket)
	}}
	c, _, e := ws.Dial(x.ctx, "http://localhost/api/"+path, &ws.DialOptions{HTTPClient: &http.Client{Transport: tr}, Subprotocols: []string{proto}})
	if e != nil {
		t.Fatal(e)
	}
	c.SetReadLimit(maxMessage)
	t.Cleanup(func() { c.CloseNow() })
	return c
}

func (x *testWire) send(m M) {
	b, e := json.Marshal(m)
	if e != nil {
		x.t.Fatal(e)
	}
	if e = x.ctl.Write(x.ctx, ws.MessageText, b); e != nil {
		x.t.Fatal(e)
	}
}

func (x *testWire) read() M {
	_, b, e := x.ctl.Read(x.ctx)
	if e != nil {
		x.t.Fatal(e)
	}
	var m M
	if e = json.Unmarshal(b, &m); e != nil {
		x.t.Fatal(e)
	}
	return m
}

func (x *testWire) call(name string, a M) M {
	x.t.Helper()
	x.i++
	id := strconv.Itoa(x.i)
	x.send(M{"type": "request", "method": name, "id": id, "payload": a})
	for {
		m := x.read()
		if m["type"] == "event" {
			continue
		}
		if m["id"] != id || m["error"] != nil {
			x.t.Fatalf("%s: %v", name, m)
		}
		return obj(m["payload"])
	}
}

func newWire(t *testing.T, socket, resume string) *testWire {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	x := &testWire{t: t, ctx: ctx, socket: socket}
	x.ctl = x.dial(control, "control")
	x.send(M{"type": "hello", "client": M{"kind": "app", "name": "test"}, "api_revision": 31, "api_min_revision": 31, "reconnect_token": resume})
	x.welcome = x.read()
	if x.welcome["protocol"] != control {
		t.Fatal(x.welcome)
	}
	return x
}

func (x *testWire) binary(ds *ws.Conn) []byte {
	k, b, e := ds.Read(x.ctx)
	if e != nil || k != ws.MessageBinary {
		x.t.Fatal(k, e)
	}
	return b
}

func (x *testWire) open(msg []byte) (*ws.Conn, []byte) {
	ds := x.dial(termProto, "data")
	if e := ds.Write(x.ctx, ws.MessageBinary, msg); e != nil {
		x.t.Fatal(e)
	}
	return ds, x.binary(ds)
}

func testDir(t *testing.T) string {
	d, e := os.MkdirTemp("/tmp", "rootplex-test-")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func TestTerminalWire(t *testing.T) {
	dir := testDir(t)
	sock, stop := startTest(t, dir)
	defer func() { stop() }()
	x := newWire(t, sock, "")
	create := x.call("session.create", M{"label": "sample", "initial_windows": []M{{"layout": M{"block": M{"flavor": termCreator + ".shell", "options": M{"shell": "none", "command": []string{"/bin/cat"}}}}}}})
	sid := str(create, "session_id")
	boot := x.call("session.bootstrap", M{"event_scope": "session", "data_tickets": []M{{"creator_name": termCreator, "data_ref_id": "terminal", "subprotocol": termProto}}})
	if obj(obj(boot["selected_session"])["view"])["session_id"] != sid {
		t.Fatal(boot)
	}
	ticket := obj(arr(boot["data_tickets"])[0])
	if ticket["subprotocol"] != termProto {
		t.Fatal("missing ticket subprotocol")
	}
	bid := str(ticket, "block_id")
	x.call("session.own_block", M{"session_id": sid, "block_ids": []string{bid}, "mode": "take"})
	x.call(termCreator+".resize", M{"session_id": sid, "block_id": bid, "args": M{"columns": 105, "rows": 33}})
	raw, _ := base64.RawURLEncoding.DecodeString(str(ticket, "ticket"))
	hello := append([]byte{1}, raw...)
	ds, welcome := x.open(hello)
	if len(welcome) != 32 || welcome[0] != 0x81 {
		t.Fatal(welcome)
	}
	snapshot := x.binary(ds)
	if !bytes.HasPrefix(snapshot, []byte("GHOSTSNP")) {
		t.Fatalf("bad snapshot: %d bytes", len(snapshot))
	}
	if !bytes.Contains(snapshot, []byte(`"cols":105`)) {
		t.Fatal("missing initial resize")
	}
	ds.CloseNow()
	_, reject := x.open(hello)
	if !bytes.Equal(reject, []byte{0x82, 1}) {
		t.Fatal(reject)
	}
	x.call(termCreator+".write", M{"session_id": sid, "block_id": bid, "args": M{"data": "hello-stream\r"}})
	resume := binary.LittleEndian.AppendUint64(append([]byte{2}, welcome[1:17]...), uint64(len(snapshot)))
	ds, second := x.open(resume)
	if len(second) != 32 || !bytes.Equal(welcome[24:], second[24:]) || bytes.Equal(welcome[1:17], second[1:17]) {
		t.Fatal("resume lost terminal data")
	}
	var data []byte
	for !bytes.Contains(data, []byte("hello-stream")) {
		data = append(data, x.binary(ds)...)
	}
	if !bytes.HasPrefix(data, []byte("hello-stream")) {
		t.Fatalf("unexpected replay prefix: %q", data)
	}
	cl := obj(x.welcome["client"])
	x.ctl.CloseNow()
	x = newWire(t, sock, str(cl, "reconnect_token"))
	if newc := obj(x.welcome["client"]); newc["id"] != cl["id"] || !flag(newc, "resumed") {
		t.Fatal(newc)
	}
	x.call("session.attach", M{"session_id": sid})
	x.ctl.Close(1000, "")
	ds.Close(1000, "")
	firstStop := stop
	stop = func() {}
	firstStop()
	sock, stop = startTest(t, dir)
	x = newWire(t, sock, "")
	x.call("session.attach", M{"session_id": sid})
	f := x.call(termCreator+".format", M{"session_id": sid, "block_id": bid, "args": M{"trim": true}})
	if !bytes.Contains([]byte(str(f, "content")), []byte("hello-stream")) {
		t.Fatal("missing restored content", f)
	}
	x.call("session.destroy", M{"session_id": sid})
}

func TestActions(t *testing.T) {
	sock, stop := startTest(t, testDir(t))
	defer stop()
	x := newWire(t, sock, "")
	info := x.call("help.all", nil)
	if n := len(arr(info["methods"])); n != 84 {
		t.Errorf("method count %d", n)
	}
	x.call("client.set_script", M{"scripts": []M{{"source": `rootplex.action{name="test",run=function(ctx,args)
 rootplex.client.queue("client.tab.new", {label=args.label})
 return rootplex.call("session.create",{label=args.label})
 end}`}}})
	result := x.call("client.action", M{"action": "test", "args": M{"label": "calls"}})
	if len(arr(result["client_actions"])) != 1 || str(obj(result["result"]), "session_id") == "" {
		t.Fatal(result)
	}
	x.call("client.keymap", M{"actions": []M{{"name": "client.tab.new"}}})
	caller := newWire(t, sock, "")
	caller.send(M{"type": "request", "id": "1", "method": "client.perform", "payload": M{"client_id": obj(x.welcome["client"])["id"], "action": "client.tab.new"}})
	caller.i = 1
	for {
		m := obj(x.read()["payload"])
		if str(m, "type") != "client_perform_requested" {
			continue
		}
		caller.call("server.status", nil)
		x.call("client.reply", M{"call_id": obj(m["payload"])["call_id"], "result": "ok"})
		break
	}
	if m := caller.read(); obj(m["payload"])["result"] != "ok" {
		t.Fatal(m)
	}
}
