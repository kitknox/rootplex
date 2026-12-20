package cli

import (
	"encoding/json"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	if o, err := parse([]string{"send", "--submit", "hello"}); err != nil || !o.on("submit") {
		t.Fatal(o, err)
	}
	t.Setenv("COPY_ME", "value")
	o, e := parse([]string{"new", "dev", "--window", "work", "--env", "COPY_ME", "--env", "FOO=bar", "--", "sh", "-c", "echo --json"})
	if e != nil || o.command != "new" || o.flags["window"] != "work" || !slices.Equal(o.program, []string{"sh", "-c", "echo --json"}) || o.env["COPY_ME"] != "value" || o.env["FOO"] != "bar" {
		t.Fatal(o, e)
	}
	o, e = parse([]string{"ls", "-q", "--short=false"})
	if e != nil || !o.on("quiet") || o.on("short") {
		t.Fatal(o, e)
	}
	o, e = parse([]string{"-C", "iphone", "do", "client.browser.open", "url=https://localhost:3000", "--json"})
	if e != nil || !o.on("json") || o.flags["client"] != "iphone" || o.arg(0) != "client.browser.open" || o.arg(1) != "url=https://localhost:3000" {
		t.Fatal(o, e)
	}
	for _, args := range [][]string{{"ls", "--invalid"}, {"send", "-b"}, {"window", "ls", "--short=abc"}} {
		if _, err := parse(args); err == nil {
			t.Fatal("accepted invalid options", args)
		}
	}
}

func TestSocketURL(t *testing.T) {
	u, e := endpointURL("/tmp/path with spaces/control.sock")
	if e != nil || u.String() != "unix:///tmp/path%20with%20spaces/control.sock" {
		t.Fatal(u, e)
	}
	if _, e = endpointURL("unix://relative"); e == nil {
		t.Fatal("accepted non-local socket")
	}
}

func TestKeyAndPlacement(t *testing.T) {
	if k := keyEvent("ctrl+c", "press"); k["key"] != "key_c" || k["mods"] != "ctrl" || k["text"] != "" {
		t.Fatal(k)
	}
	if k := keyEvent("shift+left", "release"); k["key"] != "arrow_left" || k["action"] != "release" {
		t.Fatal(k)
	}
	o, _ := parse([]string{"split", "--ratio", "30%"})
	c := client{options: o}
	p := M{}
	if e := c.position(p, "below"); e != nil || p["side"] != "after" || p["ratio"] != 0.7 || p["direction"] != "vertical" {
		t.Fatal(p, e)
	}
}

func captureCLI(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	old := os.Stdout
	os.Stdout = f
	defer func() { os.Stdout = old }()
	runErr := fn()
	if _, err = f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), runErr
}

// Discovery only changes the session created here. To run this against
// another server implementation, set ROOTPLEX_TEST_ENDPOINT to its
// private test socket. Otherwise, start an isolated local server.
func TestDiscovery(t *testing.T) {
	endpoint := os.Getenv("ROOTPLEX_TEST_ENDPOINT")
	if endpoint == "" {
		_, endpoint = startTestServer(t)
	}
	run := func(args ...string) string {
		t.Helper()
		out, err := captureCLI(t, func() error { return Run(endpoint, 5*time.Second, args) })
		if err != nil {
			t.Fatal(args, err)
		}
		return out
	}
	check := func(args ...string) M {
		t.Helper()
		var reply M
		if err := json.Unmarshal([]byte(run(args...)), &reply); err != nil {
			t.Fatal(err)
		}
		return reply
	}
	who := check("whoami", "--json")
	if who["endpoint"] == nil || who["host_id"] == nil || who["rex_version"] == nil {
		t.Fatal(who)
	}
	sid := strings.TrimSpace(run("new", "cli-test", "--shell=none", "--", "/bin/cat"))
	if !strings.HasPrefix(sid, "session:") {
		t.Fatal(sid)
	}
	defer run("kill", sid)
	if !strings.Contains(run("ls", "-q", "--short=false"), sid) {
		t.Fatal("session missing")
	}
	if len(arr(check("ls", "--json")["sessions"])) == 0 {
		t.Fatal("missing session list")
	}
	if check("client", "ls", "--json")["clients"] == nil {
		t.Fatal("missing clients")
	}
	run("send", "-s", sid, "discovery")
	run("send-key", "-s", sid, "enter")
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(run("capture", "-s", sid, "--format=vt", "--trim"), "discovery") {
		if time.Now().After(deadline) {
			t.Fatal("capture did not include terminal output")
		}
		time.Sleep(20 * time.Millisecond)
	}
	run("split", "-s", sid, "--shell=none", "--", "/bin/cat")
	if len(arr(check("block", "ls", "-s", sid, "--json")["blocks"])) != 2 {
		t.Fatal("split failed")
	}
	run("focus", "-s", sid, "left")
	run("zoom", "-s", sid, "--on")
	run("zoom", "-s", sid, "--off")
	run("window", "rename", "-s", sid, "renamed")
	view := check("api", "call", "-s", sid, "session.view")
	if obj(arr(view["windows"])[0])["label"] != "renamed" {
		t.Fatal(view)
	}
}

func TestScriptUsageErrors(t *testing.T) {
	for _, command := range []string{
		"run --ratio 20 -- echo", "run -b editor -- echo", "run -w 2 -- echo",
		"run --interactive --shell=none -- echo", "split --shell=none", "window new --interactive",
		"run --split= -- echo", "new --env =empty",
		"split --split=bogus", "run --split=left --ratio=100 -- echo",
		"wait --for 0 foo", "events --for -1s", "do --for foo -e 1",
		"ls -q --json", "api list --quiet --json", "block ls -A --json",
		"window move --index 1 --focus", "session move", "window close", "block rename",
		"kill", "send-key", "send-key --action bogus enter", "unknown-command",
	} {
		t.Run(command, func(t *testing.T) {
			args := strings.Fields(command)
			if NeedsServer(args) {
				t.Fatal("invalid command would start a server")
			}
			out, err := captureCLI(t, func() error { return Run("", 0, args) })
			if ExitCode(err) != 2 || out != "" {
				t.Fatalf("got status %d, output %q, error %v", ExitCode(err), out, err)
			}
		})
	}
}

func TestScriptingAndListScopes(t *testing.T) {
	for _, key := range append(contextVariables("SESSION"), contextVariables("BLOCK")...) {
		t.Setenv(key, "")
	}
	_, endpoint := startTestServer(t)
	run := func(status int, args ...string) string {
		t.Helper()
		out, err := captureCLI(t, func() error { return Run(endpoint, 3*time.Second, args) })
		if ExitCode(err) != status {
			t.Fatalf("%s returned %d, want %d, output %q, error %v", args, ExitCode(err), status, out, err)
		}
		return out
	}
	run(3, "wait", "missing", "--json")
	run(3, "api", "call", "no.such.method")
	run(2, "api", "call", "session.create", "[]")
	run(2, "api", "call", "session.view", `{"session_id":false}`)
	run(0, "new", "first", "--window", "main", "--shell=none", "--", "/bin/cat")
	windowID := strings.TrimSpace(run(0, "window", "new", "extra", "--shell=none", "--", "/bin/cat"))
	if !strings.HasPrefix(run(0, "window", "ls"), "#") {
		t.Error("unexpected session column for one session")
	}
	run(0, "new", "second", "--window", "main", "--shell=none", "--", "/bin/cat")
	run(3, "capture", "-w", "main")
	run(2, "window", "ls", "--json")
	run(3, "block", "ls", "-w", "main")
	for _, query := range []string{"2", "extra", windowID} {
		rows := strings.Split(strings.TrimSpace(run(0, "block", "ls", "-w", query)), "\n")
		if len(rows) != 2 || !strings.HasPrefix(rows[0], "SESSION") || !strings.HasPrefix(strings.Join(strings.Fields(rows[1]), " "), "first 2 ") {
			t.Fatal("window selection across sessions", rows)
		}
	}
	bid := strings.TrimSpace(run(0, "block", "ls", "-Aq", "-w", "extra"))
	if !strings.HasPrefix(bid, "block:") || strings.Contains(bid, "\n") {
		t.Fatalf("expected one full ID, got %q", bid)
	}
	var list M
	if err := json.Unmarshal([]byte(run(0, "block", "ls", "-s", "first", "-w", "extra", "--json")), &list); err != nil {
		t.Fatal(err)
	}
	blocks := arr(list["blocks"])
	if len(blocks) != 1 || obj(blocks[0])["block_id"] != bid || obj(blocks[0])["index"] != nil {
		t.Fatal(list)
	}
	for _, format := range []string{"text", "html", "vt"} {
		out := run(0, "capture", "--trim", "-b", bid, "--format", format)
		if !strings.HasSuffix(out, "\n") || strings.HasSuffix(out, "\n\n") {
			t.Errorf("unexpected %s ending: %q", format, out)
		}
	}
	for _, code := range []int{2, 3} {
		out := run(code, "run", "--json", "--wait", "-s", "first", "--shell=none", "--", "/bin/sh", "-c", "exit "+strconv.Itoa(code))
		if !json.Valid([]byte(out)) || !strings.Contains(out, "block_ids") {
			t.Errorf("missing creation result on child failure: %q", out)
		}
	}
}

func TestInspectSingleApp(t *testing.T) {
	for _, name := range contextVariables("CLIENT") {
		t.Setenv(name, "")
	}
	_, socket := startTestServer(t)
	inspect := func() error { return Run(socket, 3*time.Second, []string{"client", "inspect", "--json"}) }
	if err := inspect(); ExitCode(err) != 3 {
		t.Fatal("expected missing app", err)
	}
	app := &client{endpoint: socket, timeout: 3 * time.Second, options: options{command: "attach"}}
	if err := app.connect(); err != nil {
		t.Fatal(err)
	}
	defer app.conn.CloseNow()
	text, err := captureCLI(t, inspect)
	var value M
	if err != nil || json.Unmarshal([]byte(text), &value) != nil || obj(value["client"])["client_id"] != app.clientID {
		t.Fatal(text, err)
	}
}

func TestKeymapDisplay(t *testing.T) {
	payload := M{
		"bindings":    []M{{"keys": []string{"ctrl+x", "k"}, "mode": "edit", "action": "stop"}},
		"modes":       []M{{"name": "edit", "exclusive": true}},
		"diagnostics": []M{{"severity": "error", "message": "invalid binding"}},
	}
	for _, format := range []string{"false", "true"} {
		c := replyServer(t, M{"type": "response", "id": "1", "payload": payload})
		c.command = "keymap"
		c.flags = map[string]string{"json": format}
		text, err := captureCLI(t, c.actions)
		if ExitCode(err) != 1 || !strings.Contains(text, "invalid binding") {
			t.Fatal(text, err)
		}
		if c.on("json") {
			if !json.Valid([]byte(text)) {
				t.Fatal(text)
			}
		} else if !strings.Contains(text, "edit/ctrl+x k") || !strings.Contains(text, "EXCLUSIVE") {
			t.Fatal(text)
		}
	}
}

func TestEventFormats(t *testing.T) {
	event := M{"type": "session_event", "payload": M{"session_id": "session:123456", "event": M{
		"type": "window_created", "payload": M{"label": "bad\n\x1b[2K", "window_id": "window:987654"},
	}}}
	c := &client{options: options{flags: map[string]string{"short": "true"}}}
	emit := func() error { return c.printEvent(event) }
	line, err := captureCLI(t, emit)
	if err != nil || !strings.Contains(line, "window_created") || !strings.Contains(line, "987654") || strings.Count(line, "\n") != 1 || strings.Contains(line, "\x1b") {
		t.Fatalf("unsafe or incomplete event line %q, %v", line, err)
	}
	c.flags["json"] = "true"
	line, err = captureCLI(t, emit)
	expect, _ := json.Marshal(event)
	if err != nil || line != string(expect)+"\n" {
		t.Fatalf("lost event envelope: %q, %v", line, err)
	}
}

func TestConflictingCloseOptions(t *testing.T) {
	for _, rev := range []int{31, 33, 57} {
		c := &client{revision: rev}
		for _, method := range []string{"block.close", "session.close_window", "session.destroy"} {
			for _, value := range []any{true, false, nil} {
				args := M{"undoable": value, "undoable_for_secs": 0}
				if err := c.send(t.Context(), M{"method": method, "payload": args}); err == nil || !strings.Contains(err.Error(), "one undo option") {
					t.Fatalf("%s revision %d: %v", method, rev, err)
				}
			}
		}
	}
}
