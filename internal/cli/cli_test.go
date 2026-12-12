package cli

import (
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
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
		f, e := os.CreateTemp(t.TempDir(), "out")
		if e != nil {
			t.Fatal(e)
		}
		defer f.Close()
		old := os.Stdout
		os.Stdout = f
		defer func() { os.Stdout = old }()
		if e = Run(endpoint, 5*time.Second, args); e != nil {
			t.Fatal(args, e)
		}
		if _, e = f.Seek(0, 0); e != nil {
			t.Fatal(e)
		}
		b, e := io.ReadAll(f)
		if e != nil {
			t.Fatal(e)
		}
		return string(b)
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
