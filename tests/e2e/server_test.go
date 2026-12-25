//go:build integration

// Exercise the shipped executable over a private socket with real PTYs,
// one temporary home per test and no access to the user's running server.
package e2e

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	ws "github.com/coder/websocket"

	"github.com/kitknox/rootplex/internal/wire"
)

type obj = map[string]any

const term = wire.Terminal
const stream = wire.TerminalStream

var leaf = obj{"block": obj{"flavor": term + ".shell", "options": obj{"shell": "none", "command": []string{"/bin/cat"}}}}

type fixture struct {
	*testing.T
	dir, bin, socket string
	proc             *exec.Cmd
	done             chan error
	ctl              *ws.Conn
	id               int
	serverArgs       []string
	serverBinDir     string
}

func check(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}

func setup(t *testing.T) *fixture {
	t.Helper()
	return setupWith(t)
}

func setupWith(t *testing.T, args ...string) *fixture {
	t.Helper()
	f := newFixture(t, "/tmp")
	f.serverArgs = args
	f.start()
	return f
}

func newFixture(t *testing.T, tempRoot string) *fixture {
	t.Helper()
	bin := os.Getenv("ROOTPLEX_BIN")
	if bin == "" {
		bin = "../../rootplex"
	}
	bin, err := filepath.Abs(bin)
	check(t, err)
	dir, err := os.MkdirTemp(tempRoot, "rpa-")
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &fixture{T: t, dir: dir, bin: bin, socket: dir + "/sock"}
	t.Cleanup(f.stop)
	return f
}

func (f *fixture) cmd(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, f.bin, args...)
	cmd.Dir = f.dir
	cmd.Env = []string{"HOME=" + f.dir, "SHELL=/bin/sh", "PATH=/usr/bin:/bin", "XDG_STATE_HOME=" + f.dir + "/state", "XDG_CONFIG_HOME=" + f.dir + "/config"}
	return cmd
}

func (f *fixture) cli(args ...string) {
	f.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := f.cmd(ctx, append([]string{"--autostart=false", "-S", f.socket}, args...)...)
	if b, e := cmd.CombinedOutput(); e != nil {
		f.Fatalf("%v returned %v %s", args, e, b)
	}
}

func (f *fixture) stop() {
	if f.ctl != nil {
		f.ctl.CloseNow()
		f.ctl = nil
	}
	if f.proc == nil {
		return
	}
	_ = f.proc.Process.Signal(os.Interrupt)
	select {
	case e := <-f.done:
		if e != nil {
			f.Errorf("stop %v", e)
		}
	case <-time.After(5 * time.Second):
		_ = f.proc.Process.Kill()
		<-f.done
		f.Error("stop timed out")
	}
	f.proc = nil
}

func (f *fixture) start() {
	f.Helper()
	args := []string{"server", "run", "--listen", "unix://" + f.socket, "--state-dir", f.dir + "/s", "--config", "/dev/null"}
	cmd := f.cmd(context.Background(), append(args, f.serverArgs...)...)
	if f.serverBinDir != "" {
		cmd.Env = append(cmd.Env, "PATH="+f.serverBinDir+":/usr/bin:/bin")
	}
	cmd.Stderr = os.Stderr
	check(f.T, cmd.Start())
	done := make(chan error, 1)
	f.proc, f.done = cmd, done
	go func() { done <- cmd.Wait() }()
	until := time.Now().Add(5 * time.Second)
	for {
		select {
		case e := <-done:
			f.proc = nil
			f.Fatalf("unexpected server exit %v", e)
		default:
		}
		if c, e := net.DialTimeout("unix", f.socket, 100*time.Millisecond); e == nil {
			c.Close()
			break
		}
		if time.Now().After(until) {
			f.Fatal("server did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.ctl = f.dial("control", wire.Control)
	f.send(f.ctl, ws.MessageText, encode(obj{"type": "hello", "api_revision": wire.Revision, "api_min_revision": wire.Revision, "client": obj{"name": "audit", "kind": "app", "platform": "macos"}}))
	if f.read()["type"] != "welcome" {
		f.Fatal("missing welcome")
	}
}

func (f *fixture) dial(path, proto string) *ws.Conn {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", f.socket)
	}}}
	c, _, e := ws.Dial(ctx, "ws://localhost/api/"+path, &ws.DialOptions{HTTPClient: client, Subprotocols: []string{proto}})
	check(f.T, e)
	c.SetReadLimit(4 << 20)
	return c
}

func encode(v any) []byte {
	b, e := json.Marshal(v)
	if e != nil {
		panic(e)
	}
	return b
}

func (f *fixture) send(c *ws.Conn, k ws.MessageType, b []byte) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	check(f.T, c.Write(ctx, k, b))
}

func (f *fixture) recv(c *ws.Conn) []byte {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, b, e := c.Read(ctx)
	check(f.T, e)
	return b
}

func (f *fixture) read() obj {
	var r obj
	check(f.T, json.Unmarshal(f.recv(f.ctl), &r))
	return r
}

func (f *fixture) request(method string, p obj) obj {
	f.id++
	f.send(f.ctl, ws.MessageText, encode(obj{"type": "request", "id": fmt.Sprint(f.id), "method": method, "payload": p}))
	for {
		r := f.read()
		if r["type"] == "response" {
			if r["id"] != fmt.Sprint(f.id) {
				f.Fatalf("wrong response ID for %s", method)
			}
			return r
		}
	}
}

func (f *fixture) call(m string, p obj) obj {
	f.Helper()
	r := f.request(m, p)
	if r["error"] != nil {
		f.Fatalf("%s %v", m, r["error"])
	}
	x, _ := r["payload"].(obj)
	return x
}

func (f *fixture) makeSession(label string) (string, string, string, string) {
	split := obj{"split": obj{"before": leaf, "after": leaf, "direction": "horizontal"}}
	r := f.call("session.create", obj{"label": label, "initial_windows": []obj{{"layout": split}}})
	sid := r["session_id"].(string)
	f.call("session.attach", obj{"session_id": sid})
	w := r["initial_windows"].([]any)[0].(obj)
	ids := w["block_ids"].([]any)
	return sid, w["window_id"].(string), ids[0].(string), ids[1].(string)
}

func (f *fixture) ticket(s, b string) []byte {
	r := f.call("data.connect", obj{"session_id": s, "block_id": b, "subprotocol": stream, "data_ref_id": "terminal"})
	ticket, err := base64.RawURLEncoding.DecodeString(r["ticket"].(string))
	check(f.T, err)
	return append([]byte{1}, ticket...)
}

func (f *fixture) open(msg []byte) (*ws.Conn, []byte) {
	c := f.dial("data", stream)
	f.Cleanup(func() { c.CloseNow() })
	f.send(c, ws.MessageBinary, msg)
	return c, f.recv(c)
}

func TestCopyLiteral(t *testing.T) {
	f := setup(t)
	f.makeSession("work")
	for k, v := range map[string]string{"report[2].txt": "requested", "report2.txt": "different file"} {
		check(t, os.WriteFile(f.dir+"/"+k, []byte(v), 0600))
	}
	f.cli("cp", "-s", "work", "report[2].txt", ":"+f.dir+"/result")
	b, e := os.ReadFile(f.dir + "/result")
	check(t, e)
	if string(b) != "requested" {
		t.Fatalf("unexpected file contents %q", b)
	}
}

func TestTransferEndsSourceStream(t *testing.T) {
	f := setup(t)
	s, w, a, _ := f.makeSession("one")
	dst, _, _, _ := f.makeSession("two")
	old, hello := f.open(f.ticket(s, a))
	if len(hello) != 32 || hello[0] != 0x81 {
		t.Fatalf("initial hello %x", hello)
	}
	_ = f.recv(old)
	f.call("session.transfer_window", obj{"session_id": s, "to_session_id": dst, "window_id": w})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for {
		_, _, e := old.Read(ctx)
		if e == nil {
			continue
		}
		if ws.CloseStatus(e) != 4000 {
			t.Errorf("expected source close 4000, got %v", e)
		}
		break
	}
	_, reply := f.open(f.ticket(dst, a))
	if len(reply) != 32 || reply[0] != 0x81 {
		t.Errorf("destination stream rejected %x", reply)
	}
}

func TestRejectPartialFrameResume(t *testing.T) {
	f := setup(t)
	s, _, a, _ := f.makeSession("one")
	old, welcome := f.open(f.ticket(s, a))
	if len(welcome) != 32 || welcome[0] != 0x81 {
		t.Fatalf("unexpected hello %x", welcome)
	}
	snapshot := f.recv(old)
	if len(snapshot) < 13 || string(snapshot[:8]) != "GHOSTSNP" {
		t.Fatal("missing snapshot")
	}
	old.CloseNow()
	time.Sleep(100 * time.Millisecond)
	msg := binary.LittleEndian.AppendUint64(append([]byte{2}, welcome[1:17]...), 13)
	_, r := f.open(msg)
	if len(r) != 2 || r[0] != 0x82 || r[1] != 3 {
		t.Errorf("expected stale offset rejection after receiving %d bytes, got frame %x", len(snapshot), r[:min(len(r), 2)])
	}
}

func TestUndoAfterDetach(t *testing.T) {
	f := setup(t)
	s, _, a, _ := f.makeSession("one")
	f.call("block.close", obj{"session_id": s, "block_id": a, "undoable_for_secs": 60})
	f.call("session.detach", obj{"session_id": s})
	r := f.request("client.undo_close", obj{})
	e, _ := r["error"].(obj)
	if e["code"] != "not_found" {
		t.Error("client retained undo history after detach")
	}
}

func TestMoveZoom(t *testing.T) {
	f := setup(t)
	s, _, a, b := f.makeSession("one")
	f.call("session.zoom_block", obj{"session_id": s, "block_id": a, "zoom": true})
	f.call("session.move_block", obj{"session_id": s, "block_id": a, "anchor_block_id": b, "side": "after"})
	w := f.call("session.view", obj{"session_id": s})["windows"].([]any)[0].(obj)
	if w["tiled_zoomed_block_id"] != a {
		t.Errorf("moving a pane within its layer cleared its zoom")
	}
}

func TestWheelShortcut(t *testing.T) {
	f := setup(t)
	// Check capabilities before installing any bindings. A keymap can echo
	// client-provided names even on servers that reject the corresponding key.
	var keys []any
	for _, entry := range f.call("help.all", obj{})["methods"].([]any) {
		method := entry.(obj)
		if method["name"] == "client.key" {
			input := method["input_schema"].(obj)
			event := input["properties"].(obj)["key"].(obj)
			key := event["properties"].(obj)["key"].(obj)
			keys = key["enum"].([]any)
			break
		}
	}
	for _, key := range []string{"wheel_up", "wheel_down", "wheel_left", "wheel_right"} {
		if !slices.Contains(keys, any(key)) {
			t.Fatalf("client.key does not advertise %s", key)
		}
	}
	sid, _, focused, bid := f.makeSession("wheel")
	f.call("client.set_script", obj{"scripts": []any{obj{"name": "wheel.lua", "source": `rootplex.bind("ctrl+[WheelUp]", function(ctx)
  assert(rootplex.session.set_label{ label = ctx.block_id })
  return true
end)
rootplex.bind("ctrl+wheelleft", function()
  assert(rootplex.session.set_label{ label = "declined" })
  return false
end)`}}})
	step := func(key, action string) any {
		return f.call("client.key", obj{"session_id": sid, "block_id": bid, "key": obj{
			"key": key, "mods": "ctrl", "action": action, "consumed_mods": "", "text": "", "unshifted_codepoint": 0, "composing": false,
		}})["handled"]
	}
	if step("wheel_up", "press") != true || step("wheel_up", "release") != false {
		t.Fatal("only the bound press should be consumed")
	}
	view := f.call("session.view", obj{"session_id": sid})
	if view["label"] != bid || view["windows"].([]any)[0].(obj)["focused_block_id"] != focused {
		t.Fatal("wheel should target the pane under the pointer without changing focus", view)
	}
	for _, key := range []string{"wheel_down", "wheel_left", "wheel_right"} {
		if step(key, "press") != false {
			t.Fatalf("unexpectedly consumed %s", key)
		}
	}
	if f.call("session.view", obj{"session_id": sid})["label"] != "declined" {
		t.Fatal("the handler that declined the step did not run")
	}
}

func TestFreshShellAfterFullscreen(t *testing.T) {
	f := setup(t)
	s, _, a, _ := f.makeSession("one")
	modes := func() obj { return f.call(term+".modes", obj{"session_id": s, "block_id": a, "args": obj{}}) }
	f.call(term+".write", obj{"session_id": s, "block_id": a, "args": obj{"data": "primary\r\n\x1b[?1049h\x1b[?25l\x1b[?1002hfull-screen\r\n"}})
	deadline := time.Now().Add(2 * time.Second)
	for modes()["screen"] != "alternate" {
		if time.Now().After(deadline) {
			t.Fatal("fixture did not enter alternate screen")
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.stop()
	f.start()
	f.call("session.attach", obj{"session_id": s})
	m := modes()
	for _, raw := range m["modes"].([]any) {
		row := raw.(obj)
		m[row["name"].(string)] = row["set"]
	}
	if m["screen"] != "primary" || m["cursor_visible"] != true || m["mouse_event_button"] != false {
		t.Errorf("stale shell modes after restart screen=%v cursor=%v mouse=%v", m["screen"], m["cursor_visible"], m["mouse_event_button"])
	}
}

func TestUnavailableForwardOnRestart(t *testing.T) {
	f := setup(t)
	f.makeSession("work")
	path := f.dir + "/listener"
	cmd := f.cmd(context.Background(), "--autostart=false", "-S", f.socket, "forward", "new", "-s", "work", "-R", path+":"+f.dir+"/target")
	check(t, cmd.Start())
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	deadline := time.Now().Add(time.Second * 3)
	for {
		if _, e := os.Stat(path); e == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("forward did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.stop()
	if _, e := os.Stat(path); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("listener path is still occupied")
	}
	check(t, os.WriteFile(path, []byte("fixture"), 0600))
	f.start()
	if len(f.call("session.list", obj{})["sessions"].([]any)) == 0 {
		t.Error("missing saved sessions")
	}
}
