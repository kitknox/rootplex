package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This child is a real PTY process. The only input it shares with the server
// is the environment and the OSC sequence it writes to the terminal.
func TestResumeChild(t *testing.T) {
	if os.Getenv("OSC7577_TOKEN") == "" {
		t.Skip("child helper")
	}
	if len(os.Args) != 2 || os.Args[1] != "-test.run=^TestResumeChild$" {
		t.Skip("child helper")
	}
	path, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	cwd, e := os.Getwd()
	if e != nil {
		t.Fatal(e)
	}
	if !strings.HasPrefix(filepath.Base(cwd), "rootplex-test-") {
		t.Skip("child helper")
	}
	if os.Getenv("RP_TEST_REPORT") == "1" {
		encode := base64.StdEncoding.EncodeToString
		body := fmt.Sprintf("pid=%d:time=%d:argv=%s,%s:cwd=%s", os.Getpid(), time.Now().Unix(), encode([]byte(path)), encode([]byte(os.Args[1])), encode([]byte(cwd)))
		code := sha256.Sum256([]byte(body + ":" + os.Getenv("OSC7577_TOKEN")))
		fmt.Printf("\x1b]7577;%s:mac=%x\x1b\\", body, code)
	} else {
		if e := os.WriteFile("resumed", []byte("ok"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	time.Sleep(30 * time.Second)
}

func TestProgramRestart(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("program relaunch is disabled for root")
	}
	for _, revoke := range []bool{false, true} {
		t.Run(fmt.Sprintf("revoke_%t", revoke), func(t *testing.T) {
			dir, e := filepath.EvalSymlinks(testDir(t))
			if e != nil {
				t.Fatal(e)
			}
			exe, e := os.Executable()
			if e != nil {
				t.Fatal(e)
			}
			arg := "-test.run=^TestResumeChild$"
			cfg := Config{Dir: dir, Restore: true, ConfigFile: filepath.Join(dir, "init.lua"), Endpoints: []string{filepath.Join(dir, "s")}, SocketMode: 0600}
			script := fmt.Sprintf("rootplex.trust{name='restart_test',path=%q,cwd=%q,args={%q}}", exe, dir, arg)
			if e = os.WriteFile(cfg.ConfigFile, []byte(script), 0600); e != nil {
				t.Fatal(e)
			}
			start := func() func() {
				ctx, cancel := context.WithCancel(t.Context())
				ready := make(chan struct{})
				done := make(chan error, 1)
				cfg.Ready = func() error { close(ready); return nil }
				go func() { done <- Run(ctx, cfg) }()
				select {
				case e := <-done:
					cancel()
					t.Fatal(e)
				case <-ready:
				}
				stopped := false
				stop := func() {
					if !stopped {
						stopped = true
						cancel()
						if e := <-done; e != nil {
							t.Error(e)
						}
					}
				}
				t.Cleanup(stop)
				return stop
			}
			stop := start()
			x := newWire(t, cfg.Endpoints[0], "")
			opts := M{"cwd": dir, "shell": "none", "command": []string{exe, arg}, "env": M{"RP_TEST_REPORT": "1"}}
			block := M{"flavor": termCreator + ".shell", "options": opts}
			created := x.call("session.create", M{"initial_windows": []M{{"layout": M{"block": block}}}})
			sid := str(created, "session_id")
			view := obj(x.call("session.attach", M{"session_id": sid})["view"])
			bid := str(obj(arr(view["windows"])[0]), "focused_block_id")
			for deadline := time.Now().Add(4 * time.Second); ; {
				reply := x.call(termCreator+".program_resume_records", M{"session_id": sid, "block_id": bid, "args": M{}})
				records := arr(reply["records"])
				if len(records) > 0 && flag(obj(records[0]), "chosen") {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("program report was not selected: %v", records)
				}
				time.Sleep(30 * time.Millisecond)
			}
			x.ctl.Close(1000, "")
			stop()
			statePath := filepath.Join(dir, "sessions.json")
			info, e := os.Stat(statePath)
			if e != nil || info.Mode().Perm() != 0600 {
				t.Fatal("state file is not private", e)
			}
			saved, e := os.ReadFile(statePath)
			if e != nil || !strings.Contains(string(saved), arg) {
				t.Fatal("restart command not recorded", e)
			}
			if revoke {
				if e = os.WriteFile(cfg.ConfigFile, nil, 0600); e != nil {
					t.Fatal(e)
				}
			}
			stop = start()
			defer stop()
			var stateAfter state
			data, e := os.ReadFile(statePath)
			if e != nil || json.Unmarshal(data, &stateAfter) != nil || len(stateAfter.Resumes) != 0 {
				t.Fatal("report was left on disk")
			}
			if revoke {
				second := newWire(t, cfg.Endpoints[0], "")
				second.call("session.attach", M{"session_id": sid})
				process := second.call(termCreator+".process", M{"session_id": sid, "block_id": bid, "args": M{}})
				if child := obj(process["child"]); child == nil || child["path"] == exe {
					t.Fatal("expected a fresh shell", process)
				}
				return
			}
			for deadline := time.Now().Add(4 * time.Second); ; {
				data, err := os.ReadFile(filepath.Join(dir, "resumed"))
				if err == nil && string(data) == "ok" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("restart marker missing", err)
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
}
