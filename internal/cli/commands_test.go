package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestAttachAliases(t *testing.T) {
	for _, cmd := range []string{"a -rtdev", "attach --target dev --read-only", "attach-session -r -s dev"} {
		o, err := parse(strings.Fields(cmd))
		if err != nil || o.command != "attach" || !o.on("read-only") || o.flags["session"] != "dev" || !NeedsServer(strings.Fields(cmd)) {
			t.Fatal(o, err)
		}
	}
	if o, err := parse([]string{"cp", "-r", "x", ":x"}); err != nil || !o.on("recursive") {
		t.Fatal(o, err)
	}
}

func TestHelpAndCompletion(t *testing.T) {
	for name, spec := range commands {
		if canonical(name) != name {
			t.Fatalf("unexpected alias for %q", name)
		}
		for _, flag := range strings.Fields(spec.flags + " " + globalFlags) {
			if descriptions[flag] == "" {
				t.Errorf("%s lacks a description for --%s", name, flag)
			}
		}
	}
	for name, to := range aliases {
		if _, ok := commands[to]; !ok {
			t.Fatal(name, to)
		}
	}
	for _, words := range []string{"skill show", "session", "block", "--version", "whoami --help", "forward", "completion bash", "help api call", "bogus",
		"use", "use rootplex", "use rex", "use default", "help use", "use --help"} {
		if NeedsServer(strings.Fields(words)) {
			t.Errorf("unnecessary server startup for %s", words)
		}
	}
	for _, words := range []string{"capture -s lab", "-C phone actions", "session ls", "api list", "fwd new -L123:first:100", "block close x"} {
		if !NeedsServer(strings.Fields(words)) {
			t.Errorf("missing server startup for %s", words)
		}
	}
	for query, want := range map[string]string{
		"": "help", "se": "session", "session ": "inspect", "session l": "ls", "session new --sh": "--shell",
		"-S name block capture --fo": "--format", "block capture --format v": "vt",
		"capture --format=h": "--format=html", "skill setup --agent co": "codex",
		"skill setup --agent ag": "agy",
		"run --shell=n":          "--shell=none", "window focus pr": "prev", "keymap --re": "--request",
		"fwd open --": "--url-only", "help api de": "describe", "window focus n": "next",
		"us": "use", "use d": "default", "use ro": "rootplex", "use re": "rex",
		"-S re": "rex", "--server ro": "rootplex", "ls --server=re": "--server=rex",
	} {
		if got := candidates(strings.Split(query, " ")); !slices.Contains(got, want) {
			t.Errorf("%q missing %q in %q", query, want, got)
		}
	}
	if got := candidates([]string{"new", "--", "cmd", "--"}); len(got) > 0 {
		t.Fatal(got)
	}
}

// Every entry in a section must start its description in the same column.
func TestHelpLayout(t *testing.T) {
	topics := []string{""}
	for name := range commands {
		topics = append(topics, name)
	}
	for _, topic := range topics {
		out, err := captureCLI(t, func() error { return Help(strings.Fields(topic)) })
		if err != nil {
			t.Fatal(topic, err)
		}
		column, entries := 0, false
		for line := range strings.Lines(out) {
			line = strings.TrimSuffix(line, "\n")
			if !strings.HasPrefix(line, "  ") {
				column, entries = 0, line == "Commands" || line == "Options" || line == "Connection and general options"
				continue
			}
			if !entries {
				continue
			}
			if strings.Contains(line, "\t") || utf8.RuneCountInString(line) > helpWidth {
				t.Errorf("%q: bad line %q", topic, line)
			}
			// Skip the indentation, including the space reserved for a short flag.
			body := strings.TrimLeft(line, " ")
			start := len(line) - len(body)
			if start <= 6 {
				_, help, ok := strings.Cut(body, "  ")
				if !ok {
					continue // The description is on the next line.
				}
				start = len(line) - len(strings.TrimLeft(help, " "))
			}
			if column == 0 {
				column = start
			}
			if start != column {
				t.Errorf("%q: description at column %d, want %d: %q", topic, start, column, line)
			}
		}
	}
}

func TestAgentGuide(t *testing.T) {
	dir := t.TempDir()
	// Resolve macOS /var before checking symlink protections.
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("CODEX_HOME", filepath.Join(dir, ".codex"))
	guide := filepath.Join(dir, ".agents", "skills", "rootplex", "SKILL.md")
	settings := filepath.Join(dir, ".codex", "hooks.json")
	run := func(verb string, args ...string) error {
		return Run("", 0, append([]string{"skill", verb, "--agent", "codex", "--agent", "pi", "--json"}, args...))
	}
	if e := run("setup", "--dry-run"); e != nil {
		t.Fatal(e)
	}
	if _, e := os.Stat(guide); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("dry-run wrote a file", e)
	}
	if e := run("setup", "--session-naming"); e != nil {
		t.Fatal(e)
	}
	read := func(path string) string {
		t.Helper()
		b, e := os.ReadFile(path)
		if e != nil {
			t.Fatal(e)
		}
		return string(b)
	}
	if !strings.Contains(read(guide), namingGuide) {
		t.Fatal("missing naming instruction")
	}
	if _, e := os.Stat(settings); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("hook installed without --hooks")
	}
	if e := saveSkill(settings, []byte(`{"counter":9007199254740993,"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"other"}]}]}}`)); e != nil {
		t.Fatal(e)
	}
	for range 2 {
		if e := run("setup", "--hooks"); e != nil {
			t.Fatal(e)
		}
	}
	if !strings.Contains(read(guide), namingGuide) || strings.Count(read(settings), "rootplex skill show") != 1 {
		t.Fatal("setup wasn't idempotent")
	}
	if e := run("status"); e != nil {
		t.Fatal(e)
	}
	if e := run("remove"); e != nil {
		t.Fatal(e)
	}
	if _, e := os.Stat(guide); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("guide still installed")
	}
	b := read(settings)
	if strings.Contains(b, "rootplex") || !strings.Contains(b, "other") || !strings.Contains(b, "9007199254740993") {
		t.Fatal(b)
	}
	if e := saveSkill(guide, []byte("custom guide")); e != nil {
		t.Fatal(e)
	}
	if e := run("setup"); e == nil || read(guide) != "custom guide" {
		t.Fatal("unmanaged guide was replaced")
	}
	if _, _, e := editHook([]byte("{bad json"), true, "claude"); e == nil {
		t.Fatal("invalid JSON accepted")
	}
	testDir := filepath.Join(dir, "project")
	if e := os.Mkdir(testDir, 0700); e != nil {
		t.Fatal(e)
	}
	t.Chdir(testDir)
	if e := os.Symlink(dir, ".agents"); e != nil {
		t.Fatal(e)
	}
	if e := run("setup", "--project", "--force"); e == nil {
		t.Fatal("followed a symlink")
	}
}

func TestActionInput(t *testing.T) {
	args := M{}
	if e := actionArgs(args, []string{"n=2", "ok=false", "label=22", "name=test"}, M{"properties": M{"label": M{"type": "string"}}}); e != nil || args["n"] != 2.0 || args["ok"] != false || args["label"] != "22" || args["name"] != "test" {
		t.Fatal(args, e)
	}
	if e := actionArgs(args, []string{"oops"}, nil); e == nil {
		t.Fatal("malformed argument")
	}
	var c client
	file := filepath.Join(t.TempDir(), "input.lua")
	if e := os.WriteFile(file, []byte("return 42"), 0600); e != nil {
		t.Fatal(e)
	}
	if source, e := c.scriptSource(file); e != nil || !bytes.Equal([]byte(source), []byte("return 42")) {
		t.Fatal(e)
	}
}

func TestScriptRun(t *testing.T) {
	for _, key := range append(contextVariables("SESSION"), contextVariables("BLOCK")...) {
		t.Setenv(key, "")
	}
	_, socket := startTestServer(t)
	run := func(script string, args ...string) error {
		return Run(socket, 3*time.Second, append([]string{"do", "--all", "--for", "2s", "-e", script}, args...))
	}
	if e := run(`rootplex.on("session_created",function() rootplex.stop(23) end)
        rootplex.call("session.create",{label="event-test"})`); e != ExitError(23) {
		t.Fatal(e)
	}
	if e := run(`rootplex.on("session_created",function() error("handler-failed") end)
        rootplex.call("session.create",{label="event-fail"})`, "--fail-fast"); e == nil || !strings.Contains(e.Error(), "handler-failed") {
		t.Fatal(e)
	}
	start := time.Now()
	if e := Run(socket, time.Second, []string{"do", "-s", "event-test", "--for=40ms", "-e", "assert(rootplex.session_id ~= nil)"}); e != nil {
		t.Fatal(e)
	}
	if time.Since(start) < 40*time.Millisecond {
		t.Fatal("script terminated early")
	}
}

func TestStreamingInput(t *testing.T) {
	input := strings.Repeat("x", (128<<10)-1) + strings.Repeat("界", 123456)
	var out strings.Builder
	if err := sendText(strings.NewReader(input), func(s string) error {
		if len(s) == 0 || len(s) > 128<<10 || !utf8.ValidString(s) {
			t.Fatalf("invalid chunk (%d bytes)", len(s))
		}
		out.WriteString(s)
		return nil
	}); err != nil || out.String() != input {
		t.Fatal("stream corruption", err)
	}
	for _, line := range []string{"send one two", "zoom --on --off", "focus", "capture --format xml", "window move --after x --index 2"} {
		if _, err := parse(strings.Fields(line)); err == nil {
			t.Error("accepted", line)
		}
	}
}

func TestClaudeSessionHook(t *testing.T) {
	prev := []byte(`{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"rootplex skill show"}]}]}}`)
	for range 2 {
		next, managed, err := editHook(prev, true, "claude")
		if err != nil || !managed || strings.Count(string(next), "rootplex skill show") != 1 || !strings.Contains(string(next), "rootplex skill show --agent claude") {
			t.Fatal("failed to upgrade hook", err)
		}
		prev = next
	}
	next, managed, err := editHook(prev, false, "claude")
	if err != nil || !managed || strings.Contains(string(next), "rootplex") {
		t.Fatal("failed to remove Claude hook", err)
	}
}

func TestAntigravitySkill(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", home)
	t.Chdir(home)
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "antigravity-cli"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []struct {
		base string
		args []string
	}{
		{filepath.Join(home, ".gemini", "config"), nil}, // Auto-detect without agy on PATH.
		{filepath.Join(home, ".agents"), []string{"--project", "--agent", "agy", "--agent", "codex"}},
	} {
		run := func(verb string, flags ...string) {
			t.Helper()
			args := append([]string{"skill", verb}, scope.args...)
			if err := Run("", 0, append(args, flags...)); err != nil {
				t.Fatal(err)
			}
		}
		guide := filepath.Join(scope.base, "skills", "rootplex", "SKILL.md")
		hook := filepath.Join(scope.base, "hooks.json")
		run("setup", "--session-naming")
		if b, err := os.ReadFile(guide); err != nil || string(b) != agentGuide()+namingGuide {
			t.Fatal("missing guide or naming instruction", err)
		}
		if _, err := os.Stat(hook); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("unexpected hook", err)
		}
		for range 2 {
			run("setup", "--hooks")
		}
		b, err := os.ReadFile(hook)
		want := `{"rootplex":{"SessionStart":[{"command":"rootplex skill show --agent agy","type":"command"}]}}`
		var compact bytes.Buffer
		if err != nil || json.Compact(&compact, b) != nil || compact.String() != want {
			t.Fatalf("unexpected hook %s: %v", b, err)
		}
		run("remove", "--agent", "agy")
		if _, err := os.Stat(guide); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("guide still installed", err)
		}
		if b, err := os.ReadFile(hook); err != nil || strings.TrimSpace(string(b)) != "{}" {
			t.Fatalf("hook still installed %s: %v", b, err)
		}
	}
}

func TestAntigravityPreservesHooks(t *testing.T) {
	prev := []byte(`{"other":{"Stop":[]},"rootplex":{"SessionStart":[{"command":"custom","type":"command"}],"Stop":[]}}`)
	next, managed, err := editHook(prev, true, "agy")
	if err != nil || managed {
		t.Fatal(managed, err)
	}
	restored, managed, err := editHook(next, false, "agy")
	var compact bytes.Buffer
	if err != nil || !managed || json.Compact(&compact, restored) != nil || !bytes.Equal(compact.Bytes(), prev) {
		t.Fatal(string(restored), managed, err)
	}
}

func TestSimulatorCommands(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for _, args := range [][]string{{"sim", "list", "--json"}, {"sim", "fold", "120", "--device", "UDID"}, {"sim", "tap", "20", "40"}, {"sim", "open", "iPhone Duo", "--window"}, {"sim", "open", "--split", "right", "--ratio", "35"}} {
		o, err := parse(args)
		if err != nil || NeedsServer(args) || args[len(args)-1] == "--window" && !o.on("new-window") {
			t.Fatal(args, err)
		}
	}
	for _, args := range [][]string{{"sim", "tap", "20"}, {"sim", "swipe", "10", "20", "30"}, {"sim", "fold"}, {"sim", "open", "a", "b"}} {
		if _, err := parse(args); err == nil {
			t.Fatal(args)
		}
	}
	if err := Run("", 0, []string{"sim", "open"}); err == nil || !strings.Contains(err.Error(), "sim on") {
		t.Fatal(err)
	}
}

func TestSimulatorPreference(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	unmanaged := filepath.Join(home, ".claude", "skills", "rootplex", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(unmanaged), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unmanaged, []byte("custom"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		if err := Run("", 0, args); err != nil {
			t.Fatal(err)
		}
	}
	check := func(enabled bool) {
		t.Helper()
		if NeedsServer([]string{"sim", "open"}) != enabled || slices.Contains(candidates([]string{"sim", ""}), "open") != enabled {
			t.Fatal("unexpected simulator command availability", enabled)
		}
		if b, err := os.ReadFile(unmanaged); err != nil || string(b) != "custom" {
			t.Fatal("changed unmanaged guide", err)
		}
		if _, err := os.Stat(filepath.Join(project, ".claude")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("unexpected installation", err)
		}
		for _, root := range []string{home, project} {
			b, err := os.ReadFile(filepath.Join(root, ".agents", "skills", "rootplex", "SKILL.md"))
			if err != nil || string(b) != agentGuide()+namingGuide {
				t.Fatal("unexpected installed skill", err)
			}
			for _, text := range []string{"Xcode", "simulator", "sim fold"} {
				if strings.Contains(string(b), text) != enabled {
					t.Fatal(text, enabled)
				}
			}
		}
	}
	run("skill", "setup", "--agent", "codex", "--session-naming")
	run("skill", "setup", "--agent", "codex", "--session-naming", "--project")
	stale := filepath.Join(home, ".agents", "skills", "rootplex", "SKILL.md")
	if err := os.WriteFile(stale, []byte(agentGuide()+namingGuide+"stale simulator instructions"), 0600); err != nil {
		t.Fatal(err)
	}
	run("sim", "off")
	check(false)
	if runtime.GOOS != "darwin" {
		return
	}
	run("sim", "on")
	check(true)
	run("sim", "off")
	check(false)
}

func TestSimulatorTargetFollowsCallingPane(t *testing.T) {
	t.Setenv("CODEX_THREAD_ID", "")
	_, socket := startTestServer(t)
	u, err := endpointURL(socket)
	if err != nil {
		t.Fatal(err)
	}
	c := client{endpoint: u.String(), timeout: 3 * time.Second, options: options{flags: map[string]string{}}}
	if err = c.connect(); err != nil {
		t.Fatal(err)
	}
	defer c.conn.CloseNow()
	layout := M{"block": M{"flavor": terminal + ".shell", "options": M{"shell": "none", "command": []string{"/bin/cat"}}}}
	r, err := c.call("session.create", M{"initial_windows": []M{{"layout": layout}}})
	if err != nil {
		t.Fatal(err)
	}
	sid := str(r, "session_id")
	caller := arr(obj(arr(r["initial_windows"])[0])["block_ids"])[0].(string)
	t.Setenv("ROOTPLEX_BLOCK_ID", caller)
	t.Setenv("ROOTPLEX_SESSION_ID", sid)
	if _, err = c.attach(sid); err != nil {
		t.Fatal(err)
	}
	other, err := c.call("session.new_window", M{"session_id": sid, "layout": layout, "focus": true})
	if err != nil {
		t.Fatal(err)
	}
	focused := arr(other["block_ids"])[0].(string)
	for _, want := range []string{caller, focused} {
		target, err := c.simulatorTarget()
		if err != nil || target["session_id"] != sid || target["block_id"] != want {
			t.Fatalf("want %s, got %v, %v", want, target, err)
		}
		c.flags["block"] = focused
	}
	delete(c.flags, "block")
	c.flags["session"] = sid
	t.Setenv("ROOTPLEX_BLOCK_ID", "block:gone")
	if target, err := c.simulatorTarget(); err == nil {
		t.Fatalf("used focused pane for stale caller: %v", target)
	}
	t.Setenv("ROOTPLEX_BLOCK_ID", focused)
	t.Setenv("CODEX_THREAD_ID", "unreported")
	if target, err := c.simulatorTarget(); err == nil {
		t.Fatalf("trusted daemon environment: %v", target)
	}
	c.flags["block"] = caller
	if target, err := c.simulatorTarget(); err != nil || target["block_id"] != caller {
		t.Fatal(target, err)
	}
}

func TestCodexCaller(t *testing.T) {
	const thread = "01234567-89ab-cdef-0123-456789abcdef"
	t.Setenv("ROOTPLEX_SESSION_ID", "old")
	t.Setenv("ROOTPLEX_BLOCK_ID", "old-pane")
	record := func(exe, id string, trusted, chosen bool) M {
		return M{"command": []any{exe, "resume", id, "--no-daemon"}, "trusted": trusted, "chosen": chosen}
	}
	valid := record("/usr/bin/codex", thread, true, true)
	records := map[string][]any{
		"old-pane": {
			record("codex", "another", true, true),
			record("codex", thread, false, true),
			record("codex", thread, true, false),
			record("other", thread, true, true),
		},
		"new-pane": {valid},
	}
	call := func(method string, args M) (M, error) {
		switch method {
		case "session.attach_all":
			return M{"sessions": []any{M{"session_id": "old"}, M{"session_id": "new"}}}, nil
		case "session.list_blocks":
			sid := str(args, "session_id")
			return M{"blocks": []any{M{"creator_name": terminal, "block_id": sid + "-pane", "window_id": sid + "-window"}}}, nil
		case terminal + ".program_resume_records":
			return M{"records": records[str(args, "block_id")]}, nil
		}
		t.Fatal(method)
		return nil, nil
	}
	got, err := codexCaller(thread, call)
	if err != nil || got["block_id"] != "new-pane" || got["session_id"] != "new" || got["window_id"] != "new-window" {
		t.Fatal(got, err)
	}
	records["new-pane"] = nil
	if _, err = codexCaller(thread, call); err == nil {
		t.Fatal("accepted unrelated or untrusted record")
	}
	records["new-pane"], records["old-pane"] = []any{valid}, []any{valid}
	if _, err = codexCaller(thread, call); err == nil {
		t.Fatal("accepted duplicate thread")
	}
}

func TestSimulatorAutomationArguments(t *testing.T) {
	for _, line := range []string{
		"sim hover --id field --modifiers shift --duration 2s", "sim click --label Send --modifiers command+shift",
		"sim pointer move 10 20", "sim pointer hide", "sim drag 0 0 10 20 --pointer",
		"sim longpress --id field --duration 850ms", "sim tap --label Send --count 2",
		"sim wait --gone --label Done --for 3s", "sim drag 0 0 70 80 --hold 1s --duration 200ms",
		"sim twist 80 80 20 -90", "sim location set -23.4,8.5", "sim screenshot --points --crop 1,2,3,4",
		"sim relaunch app --env MODE=demo -- -debug", "sim inspect", "sim displays --json",
		"sim boot UDID", "sim boot --device UDID", "sim restart", "sim shutdown", "sim shutdown UDID", "sim shutdown --all",
	} {
		if _, err := parse(strings.Fields(line)); err != nil {
			t.Errorf("%s: %v", line, err)
		}
	}
	for _, line := range []string{
		"sim hover", "sim hover 1 2 --id field", "sim click --id a --label b", "sim pointer hide 1", "sim pointer move 1",
		"sim find", "sim wait --gone", "sim tap 1 2 --label Tap", "sim longpress --label x --id y",
		"sim key cmd+a --count 2", "sim swipe 1 2 3 4 --hold 1s", "sim record", "sim privacy grant camera",
		"sim boot a b", "sim boot a --device b", "sim open a --device b", "sim boot --all", "sim restart --all",
		"sim shutdown a --all", "sim shutdown --device a --all",
	} {
		if _, err := parse(strings.Fields(line)); err == nil {
			t.Errorf("accepted %s", line)
		}
	}
}
