package server

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	ws "github.com/coder/websocket"

	"github.com/kitknox/rootplex/internal/transfer"
	"github.com/kitknox/rootplex/internal/wire"
)

func sessionFixture(t *testing.T) (*testWire, string, string, string) {
	t.Helper()
	path, stop := startTest(t, testDir(t))
	t.Cleanup(stop)
	x := newWire(t, path, "")
	leaf := M{"block": M{"flavor": termCreator + ".shell", "options": M{"login": false, "shell": "none", "command": []string{"/bin/cat"}}}}
	sid := str(x.call("session.create", M{"initial_windows": []M{{"layout": leaf}}}), "session_id")
	view := obj(x.call("session.attach", M{"session_id": sid})["view"])
	w := obj(arr(view["windows"])[0])
	return x, sid, str(w, "window_id"), str(w, "focused_block_id")
}

func (x *testWire) hello(ticket M) []byte {
	x.t.Helper()
	key, err := base64.RawURLEncoding.DecodeString(str(ticket, "ticket"))
	if err != nil || len(key) != 16 {
		x.t.Fatal("missing data ticket")
	}
	return append([]byte{1}, key...)
}

func (x *testWire) terminalHello(sid, bid string) []byte {
	x.t.Helper()
	return x.hello(x.call("data.connect", M{"session_id": sid, "block_id": bid, "data_ref_id": "terminal", "subprotocol": termProto}))
}

func (x *testWire) terminalData(sid, bid string) (*ws.Conn, []byte, uint64) {
	x.t.Helper()
	ds, welcome := x.open(x.terminalHello(sid, bid))
	if len(welcome) != 32 || welcome[0] != 0x81 {
		x.t.Fatal("terminal refused", welcome)
	}
	snapshot := x.binary(ds)
	if !bytes.HasPrefix(snapshot, []byte("GHOSTSNP")) {
		x.t.Fatal("expected snapshot")
	}
	if !bytes.Contains(snapshot, []byte(`"type":"resize"`)) {
		x.t.Fatal("missing initial resize after the snapshot")
	}
	return ds, welcome, uint64(len(snapshot))
}

func (x *testWire) expectClose(ds *ws.Conn, want ws.StatusCode) {
	x.t.Helper()
	for {
		_, _, err := ds.Read(x.ctx)
		if err != nil {
			if ws.CloseStatus(err) != want {
				x.t.Fatalf("expected close %d, got %v", want, err)
			}
			return
		}
	}
}

func (x *testWire) reject(hello []byte, reason byte, code ws.StatusCode) {
	x.t.Helper()
	ds, reply := x.open(hello)
	if !bytes.Equal(reply, []byte{0x82, reason}) {
		x.t.Fatalf("expected rejection %d, got %x", reason, reply)
	}
	x.expectClose(ds, code)
}

func TestExactResume(t *testing.T) {
	for _, test := range []struct {
		delta  int
		reason byte
		code   ws.StatusCode
	}{
		{-1, 3, 1008}, {1, 5, 1002},
	} {
		// A line echoed by the PTY can reach the next subscriber after
		// its initial snapshot. Give each offset its own quiet PTY.
		x, sid, _, bid := sessionFixture(t)
		ds, welcome, n := x.terminalData(sid, bid)
		ds.CloseNow()
		x.call(termCreator+".write", M{"session_id": sid, "block_id": bid, "args": M{"data": "output while disconnected\r"}})
		msg := binary.LittleEndian.AppendUint64(append([]byte{2}, welcome[1:17]...), uint64(int(n)+test.delta))
		x.reject(msg, test.reason, test.code)
		x.reject(msg, 1, 1008)
	}
}

func TestShortDataHello(t *testing.T) {
	x, _, _, _ := sessionFixture(t)
	x.reject([]byte{1, 2, 3}, 5, 1002)
}

func TestTerminalLifecycle(t *testing.T) {
	x, sid, wid, bid := sessionFixture(t)
	other := newWire(t, x.socket, "")
	other.call("session.attach", M{"session_id": sid})
	old := x.terminalHello(sid, bid)
	a, _, _ := x.terminalData(sid, bid)
	b, _, _ := other.terminalData(sid, bid)
	x.call("session.detach", M{"session_id": sid})
	x.expectClose(a, 1001)
	x.reject(old, 1, 1008)
	if err := b.Write(x.ctx, ws.MessageBinary, []byte("ignored")); err != nil {
		t.Fatal(err)
	}
	other.call(termCreator+".write", M{"session_id": sid, "block_id": bid, "args": M{"data": "still running\r"}})
	if data := x.binary(b); !bytes.HasPrefix(data, []byte("still running")) {
		t.Fatalf("second viewer lost data %q", data)
	}
	dst := str(x.call("session.create", nil), "session_id")
	x.call("session.attach", M{"session_id": sid})
	x.call("session.attach", M{"session_id": dst})
	old = x.terminalHello(sid, bid)
	x.call("session.transfer_window", M{"session_id": sid, "window_id": wid, "to_session_id": dst})
	x.expectClose(b, 4000)
	x.reject(old, 3, 1008)
	d, _, _ := x.terminalData(dst, bid)
	x.call("session.close_window", M{"session_id": dst, "window_id": wid, "undoable": true})
	x.expectClose(d, 4000)
	if got := x.call("client.undo_close", nil); got["block_id"] != bid {
		t.Fatal(got)
	}
	d, _, _ = x.terminalData(dst, bid)
	x.call("session.destroy", M{"session_id": dst, "undoable": true})
	x.expectClose(d, 4000)
	x.call("client.undo_close", nil)
	x.call("session.attach", M{"session_id": dst})
	d, _, _ = x.terminalData(dst, bid)
	x.ctl.Close(1000, "")
	x.expectClose(d, 1001)
}

func (x *testWire) bytesStream(ticket M) *ws.Conn {
	x.t.Helper()
	ds := x.dial(byteProto, "data")
	if err := ds.Write(x.ctx, ws.MessageBinary, x.hello(ticket)); err != nil {
		x.t.Fatal(err)
	}
	w := x.binary(ds)
	if len(w) != 32 || w[0] != 0x81 || binary.LittleEndian.Uint32(w[20:24]) != 0 {
		x.t.Fatal("unexpected bytes stream handshake")
	}
	return ds
}

func TestIdleUploadClose(t *testing.T) {
	x, sid, _, bid := sessionFixture(t)
	fs := str(x.call("session.new_block", M{"session_id": sid, "flavor": fsCreator + ".fs", "options": M{"working_dir": testDir(t)}}), "block_id")
	ds := x.bytesStream(x.call(fsCreator+".upload_begin", M{"session_id": sid, "block_id": fs, "args": M{"ref": "upload:" + uuid(), "path": "file", "size": 1, "entries": 1, "roots": 1}}))
	x.call("block.close", M{"session_id": sid, "block_id": fs})
	if len(x.binary(ds)) != 0 {
		t.Fatal("upload did not half-close")
	}
	x.expectClose(ds, 4000)
	batch := x.bytesStream(x.call(termCreator+".upload_begin", M{"session_id": sid, "block_id": bid, "args": M{"ref": "upload:" + uuid(), "batch": uuid(), "index": 0, "count": 2, "name": "empty", "size": 0}}))
	if err := batch.Write(x.ctx, ws.MessageBinary, nil); err != nil {
		t.Fatal(err)
	}
	closed := make(chan ws.StatusCode, 1)
	go func() {
		for {
			if _, _, err := batch.Read(x.ctx); err != nil {
				closed <- ws.CloseStatus(err)
				return
			}
		}
	}()
	if err := batch.Ping(x.ctx); err != nil {
		t.Fatal("server stopped reading after the sender finished", err)
	}
	x.call("session.detach", M{"session_id": sid})
	if code := <-closed; code != 1001 {
		t.Fatalf("expected batch cancellation with 1001, got %d", code)
	}
}

func (x *testWire) expectError(method string, payload M, code string) {
	x.t.Helper()
	x.i++
	id := strconv.Itoa(x.i)
	x.send(M{"type": "request", "method": method, "id": id, "payload": payload})
	for {
		m := x.read()
		if m["type"] == "event" {
			continue
		}
		if m["id"] != id || obj(m["error"])["code"] != code {
			x.t.Fatalf("%s expected %s, got %v", method, code, m)
		}
		return
	}
}

func TestOrderedCallsAndAttachment(t *testing.T) {
	x, sid, _, bid := sessionFixture(t)
	o := newWire(t, x.socket, "")
	o.expectError("session.list_clients", M{"session_id": sid}, "conflict")
	o.call("session.attach_all", M{"event_scope": "session"})
	o.expectError("session.own_block", M{"session_id": sid}, "bad_request")
	o.expectError("session.disown_block", M{"session_id": sid}, "bad_request")
	o.expectError("data.connect", M{"session_id": sid, "block_id": bid, "data_ref_id": "terminal"}, "conflict")
	x.expectError("data.connect", M{"session_id": sid, "block_id": bid, "data_ref_id": "terminal", "subprotocol": "bad value"}, "bad_request")
	x.call("session.own_block", M{"session_id": sid})
	previous := strconv.Itoa(x.i)
	x.call("server.status", nil)
	res := x.call("client.action", M{"session_id": sid, "block_id": bid, "action": termCreator + ".write", "args": M{"data": "test"}})
	if res["ordered_after"] != previous {
		t.Fatalf("lost ordered request ID: %v", res)
	}
}

func TestControlReconnectMetadata(t *testing.T) {
	x, sid, _, _ := sessionFixture(t)
	x.call("client.set_label", M{"label": "  display  "})
	client := obj(x.welcome["client"])
	info := func(x *testWire) M {
		return obj(obj(x.call("client.inspect", M{"client_id": client["id"]})["client"])["info"])
	}
	if info(x)["label"] != "display" {
		t.Fatal("label whitespace")
	}
	for _, l := range []string{"a\nb", strings.Repeat("é", 33)} {
		x.expectError("client.set_label", M{"label": l}, "bad_request")
	}
	x.call("session.own_block", M{"session_id": sid})
	o := newWire(t, x.socket, "")
	o.call("session.attach_all", M{"event_scope": "session"})
	event := func(name string) M {
		t.Helper()
		ev := obj(obj(obj(o.read()["payload"])["payload"])["event"])
		if ev["type"] != name {
			t.Fatalf("expected %s, got %v", name, ev)
		}
		return obj(ev["payload"])
	}
	x.ctl.CloseNow()
	if event("client_connection_changed")["connection_state"] != "lost" || event("block_owner_changed")["reason"] != "lost" {
		t.Fatal("missing connection loss")
	}
	event("session_view_changed")
	y := newWire(t, x.socket, str(client, "reconnect_token"))
	if info(y)["label"] != nil {
		t.Fatal("stale label")
	}
	if event("client_connection_changed")["connection_state"] != "connected" || event("block_owner_changed")["reason"] != "restore" {
		t.Fatal("missing owner restoration")
	}
	event("session_view_changed")
	y.call("session.destroy", M{"session_id": sid, "undoable": true})
	event("block_owner_changed")
	event("session_view_changed")
	event("client_disconnected")
	if ev := obj(o.read()["payload"]); ev["type"] != "session_destroyed" {
		t.Fatalf("missing final destruction event: %v", ev)
	}
}

func TestOversizedEventMetadata(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	l := connectionState{ctx: ctx, cancel: cancel, out: make(chan []byte, 1)}
	body := M{"creator_name": wire.Terminal, "name": "selection_copied", "block_id": "block", "payload": M{"text": strings.Repeat("a", maxMessage)}}
	p := M{"session_id": "session", "event": M{"type": "block_event", "payload": body}}
	l.event("session_event", p)
	var msg M
	if err := json.Unmarshal(<-l.out, &msg); err != nil {
		t.Fatal(err)
	}
	ev := obj(msg["payload"])
	meta := obj(ev["payload"])
	if num(msg, "seq") != 1 || ev["type"] != "event_dropped" || num(meta, "size") <= maxMessage || meta["session_id"] != "session" || meta["block_event_name"] != "selection_copied" {
		t.Fatal("incomplete event metadata")
	}
}

func TestNegotiatedRevision(t *testing.T) {
	x, sid, _, bid := sessionFixture(t)
	x.call("session.zoom_block", M{"session_id": sid, "block_id": bid, "zoom": true})
	layer := x.call("session.new_layer", M{"session_id": sid, "layout": M{"block": M{"flavor": wire.Onboarding + ".onboarding"}}, "bounds": []float64{.1, .1, .3, .4}})
	x.call("session.set_layer_state", M{"session_id": sid, "layer_id": layer["layer_id"], "state": "minimized"})
	for _, rev := range []int{0, 8, 9, 20, 21, 31, 32, 33, 34, 35, 36, 37, 44, 45, 46, 47, 48, 49, 57, 99} {
		o := &testWire{t: t, ctx: x.ctx, socket: x.socket}
		o.ctl = o.dial(control, "control")
		o.send(M{"type": "hello", "api_revision": rev})
		if welcome := o.read(); num(welcome, "api_revision") != min(rev, 57) || num(welcome, "api_server_revision") != 57 {
			t.Fatal(welcome)
		}
		boot := o.call("session.bootstrap", M{"event_scope": "session", "attach_session_ids": []string{sid}, "data_tickets": []M{{"creator_name": termCreator, "data_ref_id": "terminal", "subprotocol": termProto}}})
		status := obj(boot["server_status"])
		if (status["api_revision"] != nil) != (rev >= 2) || (status["listeners"] != nil) != (rev >= 12) || (boot["data_tickets"] != nil) != (rev >= 8) {
			t.Fatalf("status or tickets did not match revision %d", rev)
		}
		view := obj(obj(arr(boot["attached_sessions"])[0])["view"])
		for _, v := range []M{view, o.call("session.view", M{"session_id": sid})} {
			w := obj(arr(v["windows"])[0])
			block := obj(arr(obj(arr(w["layers"])[0])["blocks"])[0])
			if (block["ui"] != nil) != (rev >= 47) || (block["drop"] != nil) != (rev >= 49) {
				t.Fatalf("block revision %d: %v", rev, block)
			}
			fl := obj(arr(w["layers"])[1])
			if (w["tiled_zoomed_block_id"] != nil) != (rev >= 21) || (fl["state"] != nil) != (rev >= 9) {
				t.Fatalf("view did not match revision %d: %v", rev, v)
			}
		}
		p := M{"session_id": sid, "block_id": bid}
		desc := obj(o.call("session.describe_block", p)["block"])
		if (desc["layer_id"] != nil) != (rev >= 36) {
			t.Fatal(rev, desc)
		}
		if rev < 35 {
			o.expectError(termCreator+".input", p, "revision_too_low")
		} else {
			p["args"] = M{"parts": []M{{"text": "hi"}}}
			if num(o.call(termCreator+".input", p), "bytes_written") != 2 {
				t.Fatal(rev)
			}
		}
		if rev < 49 {
			o.expectError(termCreator+".drop", p, "revision_too_low")
		}
		if rev >= 46 {
			data := M{"session_id": sid, "block_id": bid, "data_ref_id": "terminal", "channel_nonce": "0"}
			o.expectError("data.connect", data, "bad_request")
			data["channel_nonce"] = "18446744073709551615"
			ds, welcome := o.open(o.hello(o.call("data.connect", data)))
			if len(welcome) != 32 || binary.LittleEndian.Uint64(welcome[24:]) != ^uint64(0) {
				t.Fatal("nonce mismatch", welcome)
			}
			ds.CloseNow()
		}
		if rev < 9 {
			o.expectError("session.set_layer_state", M{"session_id": sid, "layer_id": layer["layer_id"], "state": "normal"}, "revision_too_low")
		}
		if rev < 20 {
			o.expectError("client.undo_close", nil, "revision_too_low")
		} else {
			o.expectError("client.undo_close", nil, "not_found")
		}
		o.ctl.Close(1000, "")
	}
}

func TestDestroyOrder(t *testing.T) {
	x, sid, _, _ := sessionFixture(t)
	o := newWire(t, x.socket, "")
	o.call("session.attach_all", M{"event_scope": "session"})
	x.call("session.destroy", M{"session_id": sid})
	for i, want := range []string{"client_disconnected", "session_view_changed", "block_closed", "session_destroyed"} {
		m := o.read()
		ev := obj(m["payload"])
		if ev["type"] == "session_event" {
			ev = obj(obj(ev["payload"])["event"])
		}
		if ev["type"] != want || num(m, "seq") != i+1 {
			t.Fatalf("expected %s at %d, got %v", want, i+1, m)
		}
	}
}

func TestModernDropAndUndo(t *testing.T) {
	t.Setenv("TMPDIR", testDir(t))
	x, sid, _, bid := sessionFixture(t)
	o := &testWire{t: t, ctx: x.ctx, socket: x.socket}
	o.ctl = o.dial(control, "control")
	o.send(M{"type": "hello", "api_revision": 57, "api_min_revision": 31})
	if w := o.read(); num(w, "api_revision") != 57 {
		t.Fatal(w)
	}
	o.call("session.attach", M{"session_id": sid})
	payload := M{"session_id": sid, "block_id": bid, "args": M{"items": []M{{"kind": "file", "name": "sample", "size": 4}}}}
	payload["method"] = "drop"
	send := arr(o.call("block.method", payload)["send"])
	if len(send) != 1 {
		t.Fatal(send)
	}
	connect := M{"session_id": sid, "block_id": bid, "data_ref_id": obj(send[0])["ref"], "subprotocol": byteProto}
	x.expectError("data.connect", connect, "not_found")
	ds := o.bytesStream(o.call("data.connect", connect))
	o.expectError("data.connect", connect, "not_found")
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "sample", Mode: 0600, Size: 4}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("test")); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{buf.Bytes(), nil} {
		if err := ds.Write(o.ctx, ws.MessageBinary, data); err != nil {
			t.Fatal(err)
		}
	}
	if len(o.binary(ds)) != 0 {
		t.Fatal("missing EOF")
	}
	o.expectClose(ds, 1000)
	o.call("block.close", M{"session_id": sid, "block_id": bid, "undoable_for_secs": 2})
	if restored := o.call("client.undo_close", M{}); restored["block_id"] != bid && restored["window_id"] == nil {
		t.Fatal(restored)
	}
}

func TestLegacyDurationNeverClosesImmediately(t *testing.T) {
	x, sid, wid, bid := sessionFixture(t)
	for method, p := range map[string]M{"session.destroy": {}, "block.close": {"block_id": bid}, "session.close_window": {"window_id": wid}} {
		p["session_id"] = sid
		p["undoable_for_secs"] = 30
		x.expectError(method, p, "revision_too_low")
		x.call("session.describe_block", M{"session_id": sid, "block_id": bid})
	}
}
func TestPendingDropExpiry(t *testing.T) {
	batch, err := transfer.NewDropBatch("test", []any{M{"kind": "directory"}})
	if err != nil {
		t.Fatal(err)
	}
	now := batch.LastProgress()
	ref := ticket{until: now.Add(-time.Second), drop: batch}
	if ref.expired(now) || !ref.expired(now.Add(streamLifetime+time.Second)) {
		t.Fatal("pending reference did not follow batch activity")
	}
	issued := ticket{until: ref.until}
	if !issued.expired(now) {
		t.Fatal("issued ticket lifetime was extended")
	}
}
