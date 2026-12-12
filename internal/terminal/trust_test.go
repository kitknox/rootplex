package terminal

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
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
