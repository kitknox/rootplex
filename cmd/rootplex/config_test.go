package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kitknox/rootplex/internal/cli"
)

func TestConfigReports(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.lua")
	src := `rootplex.set("resume.trust.codex",false)
 rootplex.set("resume.trust.claude.flags.--example", {"keep", values=1})
 rootplex.trust{name="viewer",path="/bin/cat",cwd="/tmp"}
 rootplex.bind("ctrl+k","example")
 `
	if err := os.WriteFile(path, []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := checkConfig(&buf, "", []string{path}); err != nil || !strings.Contains(buf.String(), "viewer") || !strings.Contains(buf.String(), "codex omitted") {
		t.Fatal(buf.String(), err)
	}
	buf.Reset()
	if err := checkConfig(&buf, "", []string{"--json", path}); err != nil {
		t.Fatal(err)
	}
	var r struct {
		Path     string
		Exists   bool
		Bindings int
		Rules    []struct {
			Name string
			Rule struct{ Flags map[string]any }
		} `json:"resume_rules"`
		Omitted []any `json:"resume_rules_omitted"`
	}
	if err := json.Unmarshal(buf.Bytes(), &r); err != nil || r.Path != path || !r.Exists || r.Bindings != 1 || len(r.Rules) != 8 || len(r.Omitted) != 1 {
		t.Fatal(r, err)
	}
	seen := false
	for _, rule := range r.Rules {
		if rule.Name == "claude" && rule.Rule.Flags["--example"] != nil {
			seen = true
		}
	}
	if !seen {
		t.Fatal("missing configured flag")
	}
	if err := os.WriteFile(path, []byte("not valid ("), 0600); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	if err := checkConfig(&buf, path, []string{"--json"}); cli.ExitCode(err) != 1 || !json.Valid(buf.Bytes()) || !strings.Contains(buf.String(), `"settings_incomplete":true`) {
		t.Fatal(buf.String(), err)
	}
}
