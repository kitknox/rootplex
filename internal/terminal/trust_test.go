package terminal

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func reportCommand(term *Terminal, cwd string, args ...string) {
	var encoded []string
	for _, arg := range args {
		encoded = append(encoded, base64.StdEncoding.EncodeToString([]byte(arg)))
	}
	body := fmt.Sprintf("pid=%d:time=%d:argv=%s:cwd=%s", term.cmd.Process.Pid, time.Now().Unix(), strings.Join(encoded, ","), base64.StdEncoding.EncodeToString([]byte(cwd)))
	feed(term, fmt.Sprintf("\x1b]7577;%s:mac=%x\a", body, sha256.Sum256([]byte(body+":"+term.secret))))
}

func TestTrustedResume(t *testing.T) {
	nonElevated(t)
	term := cat(t, nil)
	root := t.TempDir()
	dir := filepath.Join(root, "working")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	rule := object{"name": "cat", "path": "/bin/cat", "cwd": root, "args": []any{"-u"}}
	reportCommand(term, dir, "/bin/cat", "-u")
	if term.ResumeOptions() != nil {
		t.Fatal("trusted a command without a rule")
	}
	if r := call(t, term, "program_resume_records", nil)["records"].([]object)[0]; r["chosen"] != true || r["trusted"] != nil || r["untrusted_reason"] != "no_rule" {
		t.Fatalf("expected a review candidate only: %v", r)
	}
	term.SetTrust([]object{rule})
	launch := term.ResumeOptions()
	if launch == nil {
		t.Fatal("trusted command missing", call(t, term, "program_resume_records", nil))
	}
	rec := call(t, term, "program_resume_records", nil)["records"].([]object)[0]
	if rec["chosen"] != true || rec["trusted"] != true || rec["rule"] != "cat" {
		t.Fatal(rec)
	}
	if err := ValidateResume(launch, nil); err == nil {
		t.Fatal("saved command trusted after removal of rules")
	}
	restored, err := Start(Options{Resume: true, Trust: []object{rule}, Args: launch})
	if err != nil {
		t.Fatal(err)
	}
	restored.Close()
	launch["initial_input"] = "echo unexpected"
	if err := ValidateResume(launch, []object{rule}); err == nil {
		t.Fatal("accepted additional options")
	}
	term.SetTrust(nil)
	if term.ResumeOptions() != nil {
		t.Fatal("retained revoked rule")
	}
}

func TestUnavailableTrustPaths(t *testing.T) {
	nonElevated(t)
	root := t.TempDir()
	valid := object{"name": "cat", "path": "/bin/cat", "cwd": root}
	term := cat(t, nil)
	reportCommand(term, root, "/bin/cat")
	for _, missing := range []object{
		{"name": "uninstalled", "path": filepath.Join(root, "missing"), "cwd": root},
		{"name": "moved", "path": "/bin/cat", "cwd": filepath.Join(root, "missing")},
	} {
		if err := ValidateTrust(missing); err != nil || TrustAvailability(missing) == nil {
			t.Fatalf("expected a valid, inactive rule: %v", err)
		}
		term.SetTrust([]object{missing})
		if term.ResumeOptions() != nil {
			t.Fatal("missing path still authorized a restart")
		}
		term.SetTrust([]object{missing, valid})
		launch := term.ResumeOptions()
		if launch == nil || ValidateResume(launch, []object{missing, valid}) != nil || ValidateResume(launch, []object{missing}) == nil {
			t.Fatal("unavailable paths affected unrelated rules")
		}
	}
}

func TestRestrictedLaunchSettings(t *testing.T) {
	nonElevated(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env := object{"NOTES_PROFILE": "work", "NOTES_COLOR": "teal"}
	term, err := Start(Options{Args: object{"cwd": dir, "shell": "none", "command": []string{"/bin/cat", "-u"}, "env": env}})
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	reportCommand(term, dir, "/bin/cat")
	rule := object{
		"name": "cat", "path": "/bin/cat", "cwd": dir,
		"restart": []any{"-u"}, "except": []any{"run"},
		"env": object{"NOTES_PROFILE": []any{"work", "home"}, "NOTES_COLOR": []any{"teal"}},
	}
	rules := []object{rule}
	term.SetTrust(rules)
	launch := term.ResumeOptions()
	records := func() object { return call(t, term, "program_resume_records", nil)["records"].([]object)[0] }
	rec := records()
	if launch == nil || rec["trusted"] != true || !slices.Equal(rec["command"].([]string), []string{"/bin/cat", "-u"}) ||
		!slices.Equal(rec["reported_command"].([]string), []string{"/bin/cat"}) ||
		!slices.Equal(rec["env"].([]string), []string{"NOTES_COLOR=teal", "NOTES_PROFILE=work"}) {
		t.Fatalf("unexpected launch record: %v", rec)
	}
	saved, err := json.Marshal(launch)
	var next object
	if err != nil || json.Unmarshal(saved, &next) != nil {
		t.Fatal("launch did not survive JSON round trip")
	}
	resumed, err := Start(Options{Resume: true, Trust: rules, Args: next})
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Close()
	if !slices.Contains(resumed.cmd.Env, "NOTES_PROFILE=work") || !slices.Equal(resumed.cmd.Args, []string{"/bin/cat", "-u"}) {
		t.Fatal("wrong launch arguments or settings")
	}
	for k, v := range (object{
		"command": []string{"/bin/cat", "-n"}, "reported_command": []string{"/bin/cat", "run"},
		"env": object{"NOTES_PROFILE": "new", "NOTES_COLOR": "teal"}, "checked_except": []string{},
	}) {
		altered := maps.Clone(next)
		altered[k] = v
		if ValidateResume(altered, rules) == nil {
			t.Fatal("accepted altered", k)
		}
	}
	for k, v := range (object{"restart": []any{"-n"}, "except": []any{"-u"}, "env": object{"NOTES_PROFILE": []any{"home"}}}) {
		changed := maps.Clone(rule)
		changed[k] = v
		if ValidateResume(next, []object{changed}) == nil {
			t.Fatal("accepted launch despite changed rule", k)
		}
	}
	delete(rule, "restart")
	rule["except"] = []string{"-u"}
	term.SetTrust(rules)
	if rec := records(); term.ResumeOptions() != nil || rec["untrusted_reason"] != "word_excepted" || rec["reported_command"] != nil || rec["env"] != nil {
		t.Fatalf("old command still trusted: %v", rec)
	}
	rule["except"] = []string{"run"}
	rule["env"] = object{"NOTES_PROFILE": []any{"home"}}
	term.SetTrust(rules)
	if term.ResumeOptions() != nil || records()["untrusted_reason"] != "env_not_allowed" {
		t.Fatal("unexpected application setting was accepted")
	}
}

func TestSettingValidation(t *testing.T) {
	rule := object{"name": "cat", "path": "/bin/cat", "cwd": t.TempDir()}
	for _, name := range []string{"PATH", "SHELL", "ENV", "DYLD_INSERT_LIBRARIES", "LD_PROFILE", "BASH_ENV", "GOFLAGS", "GIT_CONFIG", "OSC7577_TOKEN", "SSH_AUTH_SOCK", "NOTES_API_KEY", "NOTES_PROFILE="} {
		rule["env"] = object{name: []any{"work"}}
		if ValidateTrust(rule) == nil {
			t.Errorf("accepted setting %q", name)
		}
	}
	for _, label := range []string{"", "--unsafe", "../bad", "$HOME", "x=y", "a b"} {
		rule["env"] = object{"NOTES_PROFILE": []any{label}}
		if ValidateTrust(rule) == nil {
			t.Errorf("accepted value %q", label)
		}
	}
}

func TestProcessSettings(t *testing.T) {
	if len(os.Args) == 2 && os.Args[1] == "-test.run=^TestProcessSettings$" && os.Getenv("ROOTPLEXTEST_PROFILE") == "audit" {
		fmt.Println("settings ready")
		_, _ = os.Stdin.Read(make([]byte, 1))
		return
	}
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	term, err := Start(Options{Args: object{
		"shell": "none", "command": []string{path, "-test.run=^TestProcessSettings$"},
		"env": object{"ROOTPLEXTEST_PROFILE": "audit", "NOTES_THEME": "light"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	await(t, term, "settings ready")
	pid := term.cmd.Process.Pid
	got := processSettings(pid, map[string][]string{"NOTES_THEME": {"light"}})
	if len(got) != 1 || got["NOTES_THEME"] != "light" {
		t.Fatal("expected only the requested setting")
	}
	if term.shellJob(pid+1, pid, false) {
		t.Fatal("a non-shell wrapper was accepted")
	}
}

func TestExactProjectAndUUID(t *testing.T) {
	nonElevated(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	alias, child := filepath.Join(dir, "alias"), filepath.Join(dir, "child")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	rule := object{"name": "notes", "cwd": alias, "path": "/bin/cat", "exact_dir": true, "args": []any{"resume", object{"match": "uuid"}}}
	rules := []object{rule}
	term := cat(t, nil)
	term.SetTrust(rules)
	id := "01234567-ABCD-1234-aBCd-0123456789ab"
	reportCommand(term, alias, "/bin/cat", "resume", id)
	launch := term.ResumeOptions()
	if launch == nil || launch["cwd"] != dir || ValidateResume(launch, rules) != nil {
		t.Fatal("valid UUID or exact symlink-resolved directory rejected")
	}
	for _, bad := range []string{"", id[1:], id + "0", "{" + id + "}", "G" + id[1:], strings.ReplaceAll(id, "-", "")} {
		reportCommand(term, dir, "/bin/cat", "resume", bad)
		if term.ResumeOptions() != nil {
			t.Fatal("invalid UUID accepted", bad)
		}
	}
	reportCommand(term, child, "/bin/cat", "resume", id)
	launch["cwd"] = child
	if term.ResumeOptions() != nil || ValidateResume(launch, rules) == nil {
		t.Fatal("exact directory authorized descendant")
	}
	for _, bad := range []object{{"match": "text"}, {"match": "uuid", "extra": true}, {"match": 1}} {
		rule["args"] = []any{bad}
		if ValidateTrust(rule) == nil {
			t.Fatal("invalid constraint accepted", bad)
		}
	}
}

func TestTrustRejections(t *testing.T) {
	nonElevated(t)
	root := t.TempDir()
	escape := filepath.Join(root, "outside")
	if err := os.Symlink(t.TempDir(), escape); err != nil {
		t.Fatal(err)
	}
	rules := []object{
		{"name": "cat", "path": "/bin/cat", "cwd": root},
		{"name": "echo", "path": "/bin/echo", "cwd": root},
	}
	term := cat(t, nil)
	term.SetTrust(rules)
	for _, bad := range []struct {
		path, dir string
		args      []string
	}{
		{"/bin/cat", escape, nil},
		{"/bin/cat", root, []string{"-u"}},
		{"cat", root, nil},
		{"/bin/echo", root, nil},
		{"/bin/cat", t.TempDir(), nil},
	} {
		reportCommand(term, bad.dir, append([]string{bad.path}, bad.args...)...)
		if launch := term.ResumeOptions(); launch != nil {
			t.Fatalf("unexpected trusted options: %v", launch)
		}
	}
	for _, invalid := range []object{
		{"name": "cat", "path": "cat", "cwd": root},
		{"name": "cat", "path": "/bin/cat", "cwd": ""},
		{"name": "cat", "path": "/bin/cat", "cwd": root, "args": []any{42}},
		{"name": "cat", "path": "/bin/cat", "cwd": root, "extra": true},
	} {
		if ValidateTrust(invalid) == nil {
			t.Fatal("accepted", invalid)
		}
	}
}

func TestChangedResumeDirectory(t *testing.T) {
	nonElevated(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "child")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	rules := []object{{"name": "cat", "path": "/bin/cat", "cwd": root}}
	launch := object{"shell": "none", "command": []any{"/bin/cat"}, "cwd": dir}
	if err := ValidateResume(launch, rules); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), dir); err != nil {
		t.Fatal(err)
	}
	if err := ValidateResume(launch, rules); err == nil {
		t.Fatal("accepted a directory replaced by an escaping symlink")
	}
}
