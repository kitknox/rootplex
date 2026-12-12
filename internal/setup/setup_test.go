package setup

import (
	"bytes"
	"encoding/xml"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefinition(t *testing.T) {
	args := []string{"--config", `/Users/Me & You/<dir>/100% "$arg".lua`}
	path, p, err := definition("darwin", "/Users/test", "/a b/rootplex", "", args)
	if err != nil || path != "/Users/test/Library/LaunchAgents/rootplex.server.plist" {
		t.Fatal(path, err)
	}
	d := xml.NewDecoder(bytes.NewReader(p))
	var values []string
	for {
		tok, e := d.Token()
		if e == io.EOF {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
		if start, ok := tok.(xml.StartElement); ok && start.Name.Local == "string" {
			var value string
			if err := d.DecodeElement(&value, &start); err != nil {
				t.Fatal(err)
			}
			values = append(values, value)
		}
	}
	if len(values) < 6 || values[1] != "/a b/rootplex" || values[5] != args[1] {
		t.Fatal(values)
	}
	path, p, err = definition("linux", "/home/test", "/a b/rootplex", "", args)
	if err != nil || path != "/home/test/.config/systemd/user/rootplex.service" {
		t.Fatal(path, err)
	}
	if !strings.Contains(string(p), `ExecStart="/a b/rootplex" "server" "run" "--config" "/Users/Me & You/<dir>/100%% \"$$arg\".lua"`) {
		t.Error(string(p))
	}
	if _, _, err := definition("linux", "/home/test", "/exe", "", []string{"--config=x\nBad=1"}); err == nil {
		t.Fatal("control character in service definition")
	}
}

func TestGuard(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh unavailable")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".ssh", "config")
	original := []byte("# user settings\nHost local\n    Port 9901\n")
	if err := replace(path, original); err != nil {
		t.Fatal(err)
	}
	if err := updateGuard(home, true, true); err != nil {
		t.Fatal(err)
	}
	if guardInstalled(home) {
		t.Fatal("dry-run wrote files")
	}
	for range 2 {
		if err := updateGuard(home, true, false); err != nil {
			t.Fatal(err)
		}
		if !guardInstalled(home) {
			t.Fatal("missing guard")
		}
	}
	cfg, err := read(path)
	if err != nil || string(cfg) != include+string(original) {
		t.Fatalf("config %q, %v", cfg, err)
	}
	for range 2 {
		if err := updateGuard(home, false, false); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err = read(path)
	if err != nil || !bytes.Equal(cfg, original) {
		t.Fatalf("original config not restored: %q %v", cfg, err)
	}
	if err := replace(filepath.Join(home, ".ssh", "rootplex-term.inc"), []byte("user-owned")); err != nil {
		t.Fatal(err)
	}
	if err := updateGuard(home, true, false); err == nil {
		t.Fatal("overwrote user file")
	}
}

func TestEntry(t *testing.T) {
	if _, err := exec.LookPath("tic"); err != nil {
		t.Skip("tic unavailable")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".terminfo")
	if err := compile(dir); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(entryPath(home), dir) {
		t.Fatalf("missing compiled entry under %s", dir)
	}
	if got := Term(home, "auto"); got != "xterm-256color" {
		t.Fatal(got)
	}
	if got := Term(home, "custom-terminal"); got != "custom-terminal" {
		t.Fatal(got)
	}
	if got := selectTerm("", true, true); got != terminalName {
		t.Fatal(got)
	}
}
