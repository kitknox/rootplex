package server

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDefaultPrograms(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PATH", home)
	defaults := defaultPrograms()
	if len(defaults) != 9 {
		t.Fatalf("got %d program rules", len(defaults))
	}
	for name, decl := range defaults {
		if err := os.Symlink("/bin/cat", filepath.Join(home, name)); err != nil {
			t.Fatal(err)
		}
		rules, err := programRules(name, decl)
		if err != nil || len(rules) != 1 || rules[0]["path"] != filepath.Join(home, name) || rules[0]["detect"] != nil {
			t.Fatalf("%s: %v %v", name, rules, err)
		}
	}
	cfg := filepath.Join(home, "init.lua")
	const src = `
 rootplex.set("resume.trust.agy.detect",true)
 rootplex.set("resume.trust", {codex=false, vibe=false})
 rootplex.set("resume.trust.claude.dir","/tmp")
 rootplex.set("resume.trust.claude.env.CLAUDE_CONFIG_DIR",false)
 rootplex.set("resume.trust.copilot.except.workflow",false)
 rootplex.set("resume.trust.pi.env.PATH","keep")
 rootplex.trust{name="vibe",path="/bin/cat",cwd="/tmp"}
 `
	if err := os.WriteFile(cfg, []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	report, err := CheckConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]M{}
	for _, v := range report["resume_rules"].([]M) {
		listed[str(v, "name")] = v
	}
	if len(listed) != 6 || !flag(obj(listed["agy"]["rule"]), "detect") || listed["codex"] != nil || listed["copilot"] != nil || listed["pi"] != nil || listed["vibe"] == nil || flag(listed["vibe"], "built_in") {
		t.Fatalf("incorrect active rules %v", listed)
	}
	decl := obj(listed["claude"]["rule"])
	if decl["dir"] != "/tmp" || len(obj(decl["env"])) != 0 || len(obj(decl["flags"])) != 56 {
		t.Fatal("nested change lost program options")
	}
	if len(report["resume_rules_omitted"].([]M)) != 3 || len(report["diagnostics"].([]M)) != 2 {
		t.Fatal("missing diagnostics")
	}
	other, err := CheckConfig("")
	if err != nil || len(other["resume_rules"].([]M)) != 8 {
		t.Fatal("settings crossed generations", err)
	}
}

func TestCodexNpmLauncher(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	arch := map[string]string{"arm64": "aarch64", "amd64": "x86_64"}[runtime.GOARCH]
	if arch == "" {
		t.Skip("no npm build")
	}
	target := arch + "-" + map[string]string{"darwin": "apple-darwin", "linux": "unknown-linux-musl"}[runtime.GOOS]
	base := filepath.Join(dir, "node_modules", "@openai", "codex")
	launcher := filepath.Join(base, "bin", "codex.js")
	pkg := "codex-" + runtime.GOOS + "-" + map[string]string{"arm64": "arm64", "amd64": "x64"}[runtime.GOARCH]
	native := filepath.Join(base, "node_modules", "@openai", pkg, "vendor", target, "bin", "codex")
	for _, path := range []string{launcher, native} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(launcher, filepath.Join(dir, "codex")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	rules, err := programRules("codex", defaultPrograms()["codex"])
	if err != nil || len(rules) != 1 || rules[0]["path"] != native {
		t.Fatalf("wrong Codex executable %v %v", rules, err)
	}
}
