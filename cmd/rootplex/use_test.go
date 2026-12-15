package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kitknox/rootplex/internal/setup"
)

func TestServerChoice(t *testing.T) {
	base := "/home/Some User/100%/rootplex"
	local := socketURL(base + "/server.sock")
	other := socketURL("/home/Some User/100%/rex/server.sock")
	for _, tc := range []struct {
		flag, env, saved string
		want             serverChoice
	}{
		{"", "", "", serverChoice{"rootplex", local, "default"}},
		{"", "", "rootplex", serverChoice{"rootplex", local, "saved"}},
		{"", "", "rex", serverChoice{"rex", other, "saved"}},
		{"", "rootplex", "rex", serverChoice{"rootplex", local, "ROOTPLEX_SERVER"}},
		{"", other, "rootplex", serverChoice{"rex", other, "ROOTPLEX_SERVER"}},
		{"", "/tmp/demo space", "rex", serverChoice{"", "unix:///tmp/demo%20space", "ROOTPLEX_SERVER"}},
		{"rex", local, "rootplex", serverChoice{"rex", other, "-S"}},
		{"rootplex", "rex", "rex", serverChoice{"rootplex", local, "-S"}},
		{"studio", "rex", "rootplex", serverChoice{"", "studio", "-S"}},
		{"https://example.invalid", "rex", "", serverChoice{"", "https://example.invalid", "-S"}},
	} {
		if got := selectServer(base, tc.flag, tc.env, tc.saved); got != tc.want {
			t.Errorf("%+v: got %+v", tc, got)
		}
	}
	env := "https://user:secret@example.invalid/private?token=secret"
	if got := selectServer(base, "example.invalid:7297", "", "").display(); !strings.Contains(got, "https://example.invalid:7297") {
		t.Errorf("wrong default transport %q", got)
	}
	if got := selectServer(base, "", env, "").display(); !strings.Contains(got, "example.invalid") ||
		strings.Contains(got, "secret") || strings.Contains(got, "private") {
		t.Errorf("unexpected display %q", got)
	}
}

func TestUseOffline(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("ROOTPLEX_CONFIG", filepath.Join(home, "custom.lua"))
	t.Setenv("ROOTPLEX_SERVER", "")
	base, local, config := defaults()
	path := filepath.Join(home, ".config", "rootplex", "active-server")
	use := func(env string, args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := useServer(&out, base, "", env, args); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := use(""); !strings.Contains(got, "rootplex (default)") || !strings.Contains(got, base+"/server.sock") {
		t.Fatalf("default: %q", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("display created a preference", err)
	}
	if got := use(local, "rex"); !strings.Contains(got, "rex") || !strings.Contains(got, "rootplex (ROOTPLEX_SERVER)") {
		t.Errorf("masked preference: %q", got)
	}
	if got := use(""); !strings.Contains(got, "rex (saved)") || !strings.Contains(got, "/rex/server.sock") {
		t.Errorf("saved preference: %q", got)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0600 {
		t.Fatal("expected a private preference file", fi, err)
	}
	if _, err := os.Stat(config); !os.IsNotExist(err) {
		t.Fatal("use changed the server configuration", err)
	}
	for _, args := range [][]string{{"use", "typo"}, {"use", "default", "rex"}, {"use", ""}, {"use", "../demo"}, {"-S", "", "use"}} {
		if err := run(args); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
	if name, err := setup.ServerPreference(); err != nil || name != "rex" {
		t.Fatalf("invalid command changed selection to %q: %v", name, err)
	}
	if err := os.WriteFile(path, []byte("bad data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"use"}); err == nil || !strings.Contains(err.Error(), "use default") {
		t.Fatalf("invalid preference did not explain recovery: %v", err)
	}
	for range 2 {
		if got := use("", "default"); !strings.Contains(got, "rootplex (default)") {
			t.Fatal(got)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("preference file still present", err)
	}
}
