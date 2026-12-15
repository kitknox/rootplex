package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/kitknox/rootplex/internal/wire"
)

func (c *client) resource() error {
	kind, verb, _ := strings.Cut(c.command, " ")
	if c.command == "kill" {
		kind, verb = "session", "close"
	}
	if verb == "close" {
		if len(c.args) == 0 {
			return fmt.Errorf("specify a %s to close", kind)
		}
		method := map[string]string{"session": "session.destroy", "window": "session.close_window", "block": "block.close"}[kind]
		// Resolve all names first so window ordinals don't shift mid-command.
		var targets []M
		for _, name := range c.args {
			p, e := c.target(kind, name)
			if e != nil {
				return e
			}
			targets = append(targets, p)
		}
		for _, p := range targets {
			if _, e := c.call(method, p); e != nil {
				return e
			}
		}
		return nil
	}
	query := cmp.Or(c.arg(0), c.flags[kind])
	if verb == "rename" {
		if len(c.args) < 1 || len(c.args) > 2 {
			return errors.New("expected [TARGET] LABEL")
		}
		if len(c.args) == 1 {
			query = c.flags[kind]
		}
	}
	if kind == "client" {
		var id string
		if query == "" && envContext()["client_id"] == nil {
			app, err := c.singleApp("")
			if err != nil {
				return err
			}
			id = app
		} else {
			target, err := c.resolve(query, "client")
			if err != nil {
				return err
			}
			id = str(target, "client_id")
		}
		r, e := c.call("client.inspect", M{"client_id": id})
		if e != nil {
			return e
		}
		return c.describe(r)
	}
	p, e := c.target(kind, query)
	if e != nil {
		return e
	}
	switch verb {
	case "inspect":
		if kind == "block" {
			r, e := c.call("session.describe_block", p)
			if e != nil {
				return e
			}
			r["session_id"] = p["session_id"]
			return c.describe(r)
		}
		view, e := c.call("session.view", M{"session_id": p["session_id"]})
		if e != nil {
			return e
		}
		if kind == "window" {
			for _, v := range arr(view["windows"]) {
				if obj(v)["window_id"] == p["window_id"] {
					obj(v)["session_id"] = p["session_id"]
					return c.describe(obj(v))
				}
			}
			return errors.New("window no longer available")
		}
		clients, err := c.call("session.list_clients", M{"session_id": p["session_id"]})
		if err != nil {
			return err
		}
		view["clients"] = clients["clients"]
		return c.describe(view)
	case "rename":
		method := "session.set_" + kind + "_label"
		if kind == "session" {
			method = "session.set_label"
		}
		p["label"] = c.args[len(c.args)-1]
		_, e = c.call(method, p)
	case "move":
		e = c.move(kind, p)
	}
	return e
}

func (c *client) move(kind string, p M) error {
	method := "session.move"
	scope := str(p, "session_id")
	if kind == "window" {
		method = "session.move_window"
	}
	if to := c.flags["to"]; to != "" {
		if kind != "window" {
			return errors.New("--to needs a window")
		}
		dst, e := c.resolve(to, "session")
		if e != nil {
			return e
		}
		method = "session.transfer_window"
		scope = str(dst, "session_id")
		p["to_session_id"] = scope
		p["focus"] = c.on("focus")
		if _, e = c.attach(scope); e != nil {
			return e
		}
	}
	var ids []string
	if kind == "window" {
		c.flags["session"] = scope
		r, e := c.call("session.view", M{"session_id": scope})
		if e != nil {
			return e
		}
		for _, v := range arr(r["windows"]) {
			if obj(v)["window_id"] != p["window_id"] {
				ids = append(ids, str(obj(v), "window_id"))
			}
		}
	} else {
		r, e := c.call("session.list", nil)
		if e != nil {
			return e
		}
		for _, v := range arr(r["sessions"]) {
			if obj(v)["session_id"] != p["session_id"] {
				ids = append(ids, str(obj(v), "session_id"))
			}
		}
	}
	field := "before_" + kind + "_id"
	switch {
	case c.flags["index"] != "":
		idx, e := strconv.Atoi(c.flags["index"])
		if e != nil || idx < 1 || idx > len(ids)+1 {
			return errors.New("index out of range")
		}
		if idx <= len(ids) {
			p[field] = ids[idx-1]
		}
	case c.flags["before"] != "" || c.flags["after"] != "":
		t, e := c.resolve(cmp.Or(c.flags["before"], c.flags["after"]), kind)
		if e != nil {
			return e
		}
		target := str(t, kind+"_id")
		if target == p[kind+"_id"] {
			return nil
		}
		for i, id := range ids {
			if id != target {
				continue
			}
			if c.flags["after"] != "" {
				i++
			}
			if i < len(ids) {
				p[field] = ids[i]
			}
			break
		}
	case c.flags["to"] == "":
		return errors.New("choose --index, --before, --after or --to")
	}
	_, e := c.call(method, p)
	return e
}

func (c *client) watch() error {
	if c.command == "events" {
		if c.flags["session"] != "" {
			if _, e := c.session(); e != nil {
				return e
			}
		} else {
			scope := "session"
			if c.on("all") {
				scope = "all"
			}
			if _, e := c.call("session.attach_all", M{"event_scope": scope}); e != nil {
				return e
			}
		}
		return c.follow("", "", false)
	}
	if len(c.args) != 1 {
		return errors.New("wait needs one target")
	}
	kinds := []string{"session", "window", "block"}
	if c.flags["session"] != "" {
		kinds = kinds[1:]
	}
	if c.flags["window"] != "" {
		kinds = []string{"block"}
	}
	if _, e := c.call("session.attach_all", M{"event_scope": "all"}); e != nil {
		return e
	}
	t, e := c.resolve(c.arg(0), kinds...)
	if e != nil {
		return e
	}
	kind := str(t, "kind")
	id := str(t, kind+"_id")
	if kind == "block" {
		p := M{"session_id": t["session_id"], "block_id": id}
		if _, e = c.attach(str(t, "session_id")); e != nil {
			return e
		}
		description, err := c.call("session.describe_block", p)
		if err != nil {
			return err
		}
		if obj(description["block"])["creator_name"] == terminal {
			p["args"] = M{}
			proc, err := c.call(terminal+".process", p)
			if last := obj(proc["last_exit"]); last != nil {
				return c.exitStatus(last)
			}
			if err != nil && len(c.events) == 0 {
				return err
			}
			return c.follow(kind, id, true)
		}
	}
	return c.follow(kind, id, false)
}

type ExitError int

func (e ExitError) Error() string { return fmt.Sprintf("child exited with status %d", e) }

func (c *client) follow(kind, id string, child bool) error {
	ctx := context.Background()
	if interval := c.flags["for"]; interval != "" {
		d, e := time.ParseDuration(interval)
		if e != nil {
			return e
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d)
		defer cancel()
		// A cancelled read tears down the socket without a close frame,
		// which would keep the script around for client reconnection.
		stop := context.AfterFunc(ctx, func() {
			c.conn.Close(websocket.StatusNormalClosure, "deadline reached")
		})
		defer stop()
	}
	for {
		if ctx.Err() != nil {
			if kind == "script" || kind == "" {
				return nil
			}
			return ctx.Err()
		}
		var event M
		if len(c.events) > 0 {
			event = c.events[0]
			c.events = c.events[1:]
		} else {
			r, e := c.read(context.Background())
			if ctx.Err() != nil {
				continue
			}
			if e != nil {
				return e
			}
			if r["type"] != "event" {
				continue
			}
			event = obj(r["payload"])
		}
		if kind == "" {
			if e := c.printEvent(event); e != nil {
				return e
			}
			continue
		}
		if event["type"] == "session_event" {
			event = obj(obj(event["payload"])["event"])
		}
		payload := obj(event["payload"])
		if kind == "script" {
			switch event["type"] {
			case "script_stopped":
				if n, _ := payload["code"].(float64); int(n)&255 != 0 {
					return ExitError(int(n) & 255)
				}
				return nil
			case "script_error":
				err := fmt.Errorf("handler for %s failed: %s", wire.DisplayLine(str(payload, "event")), wire.DisplayLine(str(payload, "message")))
				if c.on("fail-fast") {
					return err
				}
				fmt.Fprintln(os.Stderr, err)
			}
			continue
		}
		if payload[kind+"_id"] != id {
			continue
		}
		if event["type"] == "block_event" && payload["name"] == "child_exited" && child {
			return c.exitStatus(obj(payload["payload"]))
		}
		if event["type"] != "session_destroyed" && event["type"] != kind+"_closed" {
			continue
		}
		if child {
			return errors.New("terminal closed before exit status arrived")
		}
		if c.on("json") {
			return output(payload)
		}
		return nil
	}
}

func (c *client) exitStatus(status M) error {
	if c.command == "wait" && c.on("json") {
		if e := output(status); e != nil {
			return e
		}
	}
	code, ok := status["exit_code"].(float64)
	if !ok || code < 0 {
		return errors.New("missing child exit status")
	}
	if value := int(code) % 256; value != 0 {
		return ExitError(value)
	}
	return nil
}
