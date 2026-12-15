package terminal

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestProgramFlagsFromProcess(t *testing.T) {
	flags, err := ParseProgramFlags(object{
		"--keep": "keep", "--skip": "drop", "--arg": object{"1": "keep", "values": 1},
		"--old": object{"1": "drop", "values": float64(1)}, "--maybe": object{"1": "keep", "values": "optional"},
		"--list": object{"1": "keep", "values": "many"},
	})
	if err != nil {
		t.Fatal(err)
	}
	p := ProgramPolicy{Flags: flags}
	for _, tc := range []struct{ args, want, why string }{
		{"prompt --keep --skip --arg=x --old y --arg z", "--keep --arg=x --arg z", ""},
		{"--maybe --list a b --maybe c -- --arg z", "--maybe --list a b --maybe c", ""},
		{"--old -- --keep", "", "flag_value"},
		{"--list --keep", "", "flag_value"},
		{"--arg", "", "flag_value"},
		{"--keep=x", "", "flag_value"},
		{"--unlisted", "", "flag_not_listed"},
	} {
		got, why := p.inherited(strings.Fields(tc.args))
		if why != tc.why || !slices.Equal(got, strings.Fields(tc.want)) {
			t.Errorf("flags %q became %q (%s)", tc.args, got, why)
		}
	}
	if !containsSecret(object{"PROFILE": "a-token-b"}, "token") {
		t.Error("credential included in settings")
	}
}

func TestProgramRecheck(t *testing.T) {
	if !resumeUser() {
		t.Skip("disabled for elevated accounts")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "opencode")
	if err = os.Symlink("/bin/cat", exe); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	p := &ProgramPolicy{Name: "opencode", Setting: "OPENCODE_DB"}
	rule := object{"name": "opencode", "path": exe, "cwd": dir, "bare": true, "args": []any{"--session", object{"match": "id"}}, "program": p}
	valid := object{"program_path": exe, "shell": "none", "cwd": dir, "command": []string{"opencode", "--session", "session_123"}, "env": object{"OPENCODE_DB": false}}
	if err := ValidateResume(valid, []object{rule}); err != nil {
		t.Fatal(err)
	}
	for _, fields := range []object{
		{"program_path": "/bin/cat"},
		{"env": object{"PATH": "/tmp"}},
		{"env": object{"OPENCODE_DB": "profile\ninvalid"}},
		{"command": []string{"opencode", "--session", "../../bad"}},
		{"command": []string{"opencode", "--session", strings.Repeat("a", 129)}},
		{"command": []string{"opencode", "--session", "good", "--extra"}},
		{"command": []string{exe, "--session", "good"}},
	} {
		launch := maps.Clone(valid)
		maps.Copy(launch, fields)
		if ValidateResume(launch, []object{rule}) == nil {
			t.Errorf("accepted %v", fields)
		}
	}
	if ValidateResume(valid, nil) == nil {
		t.Fatal("launch survived policy removal")
	}
	t.Setenv("SSH_AUTH_SOCK", "/server")
	t.Setenv("OPENCODE_DB", "/other-account")
	cmd, _, err := command(Options{Args: valid, Resume: true, PaneOptions: object{"env": object{"SSH_AUTH_SOCK": "/pane", "INJECT": "ignored"}}})
	if err != nil || !slices.Contains(cmd.Env, "SSH_AUTH_SOCK=/pane") || slices.Contains(cmd.Env, "OPENCODE_DB=/other-account") || slices.Contains(cmd.Env, "INJECT=ignored") {
		t.Fatalf("wrong environment after resume, err=%v", err)
	}
}

func TestCodexNativeReport(t *testing.T) {
	nonElevated(t)
	term := cat(t, nil)
	dir := t.TempDir()
	exe := filepath.Join(dir, "codex")
	if err := os.Symlink("/bin/cat", exe); err != nil {
		t.Fatal(err)
	}
	rules := []object{{"name": "codex", "path": exe, "cwd": dir, "args": []any{"resume", object{"match": "uuid"}}, "bare": true, "program": &ProgramPolicy{Name: "codex"}}}
	term.SetTrust(rules)
	id := "01234567-89ab-cdef-0123-456789abcdef"
	for _, args := range [][]string{{exe, "resume", id}, {exe, "resume", id, "--no-daemon"}} {
		reportCommand(term, dir, args...)
		launch := term.ResumeOptions()
		if launch == nil || ValidateResume(launch, rules) != nil || !slices.Equal(launch["command"].([]string), args) {
			t.Fatalf("failed to preserve %v", args)
		}
	}
	for _, args := range [][]string{{"/bin/cat", "resume", id}, {exe, "resume", "bad"}, {exe, "resume", id, "--other"}, {exe, "resume", id, "--no-daemon", "--no-daemon"}} {
		reportCommand(term, dir, args...)
		if term.ResumeOptions() != nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

func TestClaudeHookReport(t *testing.T) {
	nonElevated(t)
	term := cat(t, nil)
	dir := t.TempDir()
	exe := filepath.Join(dir, "claude")
	if err := os.Symlink("/bin/cat", exe); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	rules := []object{{"name": "claude", "path": exe, "cwd": "/", "args": []any{"--resume", object{"match": "uuid"}}, "bare": true, "program": &ProgramPolicy{Name: "claude"}}}
	term.SetTrust(rules)
	var out strings.Builder
	for _, event := range []string{`{"hook_event_name":"SessionStart","session_id":"--invalid"}`, `{"hook_event_name":"SessionEnd","session_id":"01234567-89ab-cdef-0123-456789abcdef"}`} {
		reportClaude(strings.NewReader(event), &out, term.cmd.Process.Pid, term.secret)
		if out.Len() != 0 {
			t.Fatal("reported invalid session")
		}
	}
	reportClaude(strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"01234567-89ab-cdef-0123-456789abcdef"}`), &out, term.cmd.Process.Pid, term.secret)
	feed(term, out.String())
	launch := term.ResumeOptions()
	if launch == nil || ValidateResume(launch, rules) != nil {
		t.Fatal("Claude hook did not produce a trusted resume")
	}
}
