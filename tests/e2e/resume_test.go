//go:build integration

package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestBuiltinProgramResume(t *testing.T) {
	f := newFixture(t, "")
	f.serverBinDir = f.dir
	build := exec.CommandContext(t.Context(), "go", "build", "-o", filepath.Join(f.dir, "claude"), "./testdata/reporter.go")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build OSC reporter: %v\n%s", err, out)
	}

	initial := []any{"claude", "--model", "original", "--continue"}
	create := func() obj {
		t.Helper()
		opts := obj{"shell": "none", "command": initial, "size": obj{"columns": 120, "rows": 24}}
		layout := obj{"block": obj{"flavor": term + ".shell", "options": opts}}
		session := f.call("session.create", obj{"label": "resume", "initial_windows": []obj{{"layout": layout}}})
		sid := session["session_id"]
		f.call("session.attach", obj{"session_id": sid})
		window := session["initial_windows"].([]any)[0].(obj)
		return obj{"session_id": sid, "block_id": window["block_ids"].([]any)[0], "args": obj{}}
	}
	// Read the executable's actual argv from the PTY. An old snapshot
	// contains the initial invocation, so it cannot satisfy the restart check.
	awaitLaunch := func(target obj, token bool, argv []any) {
		t.Helper()
		want := fmt.Sprintf("token=%t argv=%s", token, encode(argv))
		deadline := time.Now().Add(3 * time.Second)
		for {
			screen := f.call(term+".format", target)["content"].(string)
			if strings.Contains(screen, want) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected launch %q, captured %q", want, screen)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	f.serverArgs = []string{"--restore=false"}
	f.start()
	disabled := create()
	awaitLaunch(disabled, false, initial)
	f.stop()
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() || os.Getgid() != os.Getegid() {
		t.Skip("automatic resume is disabled for elevated accounts")
	}

	f.serverArgs = nil
	f.start()
	target := create()
	awaitLaunch(target, true, initial)
	const id = "d2e5ac87-a8d6-42ea-869b-8a18d64bbd08"
	reported := []any{"claude", "--resume", id, "--model", "reported"}
	restart := []any{"claude", "--resume", id, "--model", "original"}
	deadline := time.Now().Add(3 * time.Second)
	for {
		records := f.call(term+".program_resume_records", target)["records"].([]any)
		if len(records) == 1 {
			r := records[0].(obj)
			if r["trusted"] != true || r["chosen"] != true || r["rule"] != "claude" ||
				!reflect.DeepEqual(r["reported_command"], reported) || !reflect.DeepEqual(r["command"], restart) {
				t.Fatalf("unexpected resume record: %v", r)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected one authenticated record, got %v", records)
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.stop()
	f.start()
	f.call("session.attach", obj{"session_id": target["session_id"]})
	awaitLaunch(target, true, restart)
}
