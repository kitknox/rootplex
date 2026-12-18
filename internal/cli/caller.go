package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// A shared Codex app-server can inherit a different terminal's environment.
// Its block may even still exist. Only use the current thread's chosen,
// trusted resume record, and never infer identity from focus or screen text.
func codexCaller(thread string, call func(string, M) (M, error)) (M, error) {
	all, err := call("session.attach_all", M{"event_scope": "session"})
	if err != nil {
		return nil, err
	}
	var match M
	for _, session := range arr(all["sessions"]) {
		sid := str(obj(session), "session_id")
		list, err := call("session.list_blocks", M{"session_id": sid})
		if err != nil {
			return nil, err
		}
		for _, item := range arr(list["blocks"]) {
			b := obj(item)
			if b["creator_name"] != terminal || str(b, "window_id") == "" {
				continue
			}
			id := str(b, "block_id")
			reply, err := call(terminal+".program_resume_records", M{"session_id": sid, "block_id": id, "args": M{}})
			if err != nil {
				return nil, err
			}
			for _, value := range arr(reply["records"]) {
				record := obj(value)
				cmd := arr(record["command"])
				if record["trusted"] != true || record["chosen"] != true || len(cmd) < 3 || cmd[1] != "resume" || cmd[2] != thread {
					continue
				}
				exe, _ := cmd[0].(string)
				if filepath.Base(exe) != "codex" {
					continue
				}
				if match != nil {
					return nil, errors.New("multiple panes report this Codex thread")
				}
				match = M{"session_id": sid, "block_id": id, "window_id": b["window_id"]}
				break
			}
		}
	}
	if match == nil {
		return nil, errors.New("no pane reports a trusted resume command for this Codex thread")
	}
	return match, nil
}

func (c *client) caller() (M, error) {
	if thread := os.Getenv("CODEX_THREAD_ID"); thread != "" {
		return codexCaller(thread, c.call)
	}
	ctx := envContext()
	id := str(ctx, "block_id")
	if id == "" {
		return ctx, nil
	}
	t, err := c.resolve(id, "block")
	if err != nil {
		return nil, err
	}
	if t["block_id"] != id || str(t, "window_id") == "" {
		return nil, fmt.Errorf("inherited block %q is not in a window", id)
	}
	ctx["session_id"], ctx["window_id"] = t["session_id"], t["window_id"]
	return ctx, nil
}
