package cli

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/kitknox/rootplex/internal/server"
	"github.com/kitknox/rootplex/internal/wire"
)

func (c *client) listens() bool { return c.flags["for"] != "" || c.on("all") }

func (c *client) scriptSource(name string) (string, error) {
	if source, ok := c.flags["eval"]; ok {
		return source, nil
	}
	if name == "-" {
		if c.flags["args"] == "-" {
			return "", errors.New("stdin cannot supply both the script and its arguments")
		}
		b, err := io.ReadAll(os.Stdin)
		return string(b), err
	}
	if strings.HasSuffix(name, ".lua") || strings.ContainsRune(name, os.PathSeparator) {
		b, err := os.ReadFile(name)
		return string(b), err
	}
	return "", nil
}

// Parse JSON scalars and composite values, with plain words as strings.
func actionArgs(args M, pairs []string, schema M) error {
	for _, kv := range pairs {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return errors.New("expected KEY=VALUE")
		}
		var typed any
		if obj(obj(schema["properties"])[k])["type"] == "string" || json.Unmarshal([]byte(v), &typed) != nil {
			typed = v
		}
		args[k] = typed
	}
	return nil
}

func (c *client) actionTarget() (M, error) {
	label := c.flags["client"]
	if c.command == "actions" && label == "" {
		label = str(envContext(), "client_id")
	}
	if label != "" {
		target, e := c.resolve(label, "client")
		if e != nil {
			return nil, e
		}
		return M{"client_id": target["client_id"]}, nil
	}
	return M{}, nil
}

func (c *client) actions() error {
	if c.command == "do" && c.listens() {
		if c.on("all") {
			if _, err := c.call("session.attach_all", M{"event_scope": "all"}); err != nil {
				return err
			}
		} else if c.flags["session"] == "" && c.flags["block"] == "" && envContext()["block_id"] == nil {
			sid, err := c.session()
			if err != nil {
				return err
			}
			c.flags["session"] = sid
		}
	}
	if c.command == "keymap" {
		return c.keymap()
	}
	p, e := c.actionTarget()
	if e != nil {
		return e
	}
	if c.command == "actions" {
		method := "client.keymap"
		if p["client_id"] != nil {
			method = "client.inspect"
		}
		r, e := c.call(method, p)
		if e != nil {
			return e
		}
		if c.on("json") {
			return output(M{"actions": r["actions"]})
		}
		for _, item := range arr(r["actions"]) {
			fmt.Printf("%-36s %s\n", wire.DisplayLine(str(obj(item), "name")), wire.DisplayLine(str(obj(item), "title")))
		}
		return nil
	}
	if c.flags["block"] != "" || c.flags["session"] == "" && envContext()["block_id"] != nil {
		t, e := c.target("block", c.flags["block"])
		if e != nil {
			return e
		}
		p["block_id"], p["session_id"] = t["block_id"], t["session_id"]
	} else if c.flags["session"] != "" {
		sid, e := c.session()
		if e != nil {
			return e
		}
		p["session_id"] = sid
	}
	p["origin"] = cmp.Or(c.flags["origin"], "cli")
	if c.command == "preview" {
		return c.preview(p)
	}
	if c.command == "open" {
		if len(c.args) == 0 {
			return errors.New("specify URL or path to open")
		}
		if p["client_id"] == nil {
			id, e := c.singleApp(str(p, "session_id"))
			if e != nil {
				return e
			}
			p["client_id"] = id
		}
		p["action"] = "client.url.open"
		for _, value := range c.args {
			u, e := url.Parse(value)
			if e != nil || u.Scheme == "" {
				path, e := filepath.Abs(value)
				if e != nil {
					return e
				}
				value = (&url.URL{Scheme: "file", Path: path}).String()
			}
			p["args"] = M{"url": value}
			if _, e = c.call("client.perform", p); e != nil {
				return e
			}
		}
		return nil
	}
	name := c.arg(0)
	source, e := c.scriptSource(name)
	if e != nil {
		return e
	}
	args, e := readJSON(c.flags["args"])
	if e != nil {
		return e
	}
	first := 1
	localScript := false
	if _, ok := c.flags["eval"]; ok {
		first = 0
	}
	if source != "" || first == 0 || name == "-" || strings.HasSuffix(name, ".lua") {
		name = c.flags["action"]
		if name == "" {
			name = "cli_script"
			source = "(rootplex or rex).action{name='cli_script', title='CLI', run=function(ctx,args)\n" + source + "\nend}"
		}
		r, e := c.call("client.set_script", M{"scripts": []M{{"name": "cli.lua", "source": source}}})
		if e != nil {
			return e
		}
		diagnostics := arr(r["diagnostics"])
		for _, d := range diagnostics {
			if obj(d)["severity"] == "error" {
				return errors.New(wire.DisplayLine(str(obj(d), "message")))
			}
		}
		// Some servers accept key handlers but omit client-defined actions.
		// Decide before invoking the action so a failed call is never replayed.
		if name == "cli_script" && c.flags["action"] == "" && !c.listens() && len(diagnostics) != 0 {
			catalog, err := c.call("client.keymap", M{})
			if err != nil {
				return err
			}
			localScript = true
			for _, item := range arr(catalog["actions"]) {
				if str(obj(item), "name") == name {
					localScript = false
					break
				}
			}
		}
	}
	if name == "" {
		return errors.New("missing action or script")
	}
	method := "client.action"
	var schema M
	if p["client_id"] != nil && source == "" && strings.Contains(name, ".") {
		method = "client.perform"
	} else {
		delete(p, "client_id")
	}
	if len(c.args) > first && name != "cli_script" {
		m, q := "client.keymap", M{}
		if method == "client.perform" {
			m, q = "client.inspect", M{"client_id": p["client_id"]}
		}
		available, err := c.call(m, q)
		if err != nil {
			return err
		}
		for _, v := range arr(available["actions"]) {
			if obj(v)["name"] == name {
				schema = obj(obj(v)["args"])
			}
		}
	}
	if e := actionArgs(args, c.args[first:], schema); e != nil {
		return e
	}
	p["action"], p["args"] = name, args
	if method == "client.action" && p["session_id"] == nil && strings.Contains(name, ".") {
		sid, err := c.session()
		if err != nil {
			return err
		}
		p["session_id"] = sid
	}
	var r M
	if localScript {
		r, e = server.RunClientScript(c.clientID, source, p, c.call)
	} else {
		r, e = c.call(method, p)
	}
	if e != nil {
		return e
	}
	if r["result"] != nil || c.on("json") {
		if value, ok := r["result"].(string); ok && !c.on("json") {
			fmt.Println(wire.DisplayText(value))
		} else if e := output(r["result"]); e != nil {
			return e
		}
	}
	if c.listens() {
		return c.follow("script", "", false)
	}
	return nil
}

func (c *client) keymap() error {
	file := c.flags["request"]
	if file != "" && file != "-" {
		file = "@" + file
	}
	request, err := readJSON(file)
	if err != nil {
		return err
	}
	result, err := c.call("client.keymap", request)
	if err != nil {
		return err
	}
	if err := c.describe(result); err != nil {
		return err
	}
	for _, diagnostic := range arr(result["diagnostics"]) {
		if obj(diagnostic)["severity"] == "error" {
			return ExitError(1)
		}
	}
	return nil
}
