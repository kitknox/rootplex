package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"rootplex/internal/wire"
)

var usage = `rootplex [--server ENDPOINT] [--timeout DURATION] COMMAND [OPTIONS]

  attach [SESSION] [-r]            Attach interactively. Use -r to watch only
  new [LABEL] [-- COMMAND...]       Create a session with a terminal
  ls [-q] [--short=false]          List sessions
  run -- COMMAND...                Run a command in a new window
  split [--split right|left|above|below] [-- COMMAND...]
  send [TEXT]                      Type text or read stdin
  send-key KEY...                  Send keys such as enter or ctrl+c
  capture [--format text|html|vt] [--trim] [--unwrap]
  focus TARGET|DIRECTION           Select a pane or window
  zoom [BLOCK] [--on|--off]        Toggle full-window display
  move [BLOCK] DIRECTION ANCHOR    Change the pane layout
  swap BLOCK OTHER                 Exchange two panes
  resize [BLOCK] --ratio PCT       Resize a pane within its nearest split
  resize [BLOCK] --columns N --rows N
  kill SESSION...                  End sessions
  session|window|block             Manage resources using ls, new, inspect,
                                   rename, move, focus, close or kill
  client ls|inspect                Inspect connected clients
  actions                          List available actions
  keymap [--request FILE]          Inspect key bindings
  whoami                           Inspect client and server identity
  do ACTION|SCRIPT [KEY=VALUE...]  Perform an action or run Lua
  open URL|FILE...                 Open files or URLs on a client
  cp SOURCE... DEST                Transfer files
  forward                          Manage port and socket forwarding
  events [--all]                   Stream events as JSON
  wait TARGET [--for DURATION]     Wait for a resource to close
  api list|describe|call           Discover and invoke API methods
  use [NAME|default]               Show, save or clear the local server preference
  server run|start|status|stop|logs     Manage the server
  hosts [ls|add|edit|remove|check]  Manage named servers
  completion SHELL                 Print a completion script
  server install|uninstall         Manage the per-user service
  server tailscale|pairing         Manage optional network access
  login-server                     Run the local account gateway
  config check|reload              Validate or load the configuration
  terminfo status|setup|remove     Manage terminal capabilities
  skill status|setup|remove|show   Manage the guide for coding agents
  version                          Print the version

Use -s SESSION, -w WINDOW, -b BLOCK, or -C CLIENT to select a target by
label or ID. Use --json for structured output. For a server on another host,
connect through a forwarded Unix socket or a trusted network.
`

type options struct {
	command       string
	flags         map[string]string
	repeated      map[string][]string
	args, program []string
	env           M
}

func (o options) on(k string) bool { return o.flags[k] == "true" }

func (o options) arg(i int) string {
	if i < 0 || i >= len(o.args) {
		return ""
	}
	return o.args[i]
}

func parse(args []string) (options, error) {
	o := options{flags: map[string]string{"short": "true"}, env: M{}, repeated: map[string][]string{}}
	aliases := map[string]string{"t": "session", "target": "session", "q": "quiet", "L": "local", "R": "remote", "p": "port", "r": "recursive", "v": "verbose", "s": "session", "w": "window", "b": "block", "c": "cwd", "C": "client", "h": "help", "A": "all", "e": "eval", "a": "action"}
	for i := 0; i < len(args); i++ {
		raw := args[i]
		if raw == "--" {
			if o.command == "new" || o.command == "run" || o.command == "split" || (o.command == "session" || o.command == "window") && o.arg(0) == "new" {
				o.program = args[i+1:]
			} else {
				o.args = append(o.args, args[i+1:]...)
			}
			break
		}
		if raw == "-" || !strings.HasPrefix(raw, "-") {
			if o.command == "" {
				o.command = raw
				if canonical(raw) == "attach" {
					aliases["r"] = "read-only"
				}
			} else {
				o.args = append(o.args, raw)
			}
			continue
		}
		if raw == "--version" && o.command == "" {
			o.command = "version"
			continue
		}
		if !strings.HasPrefix(raw, "--") && len(raw) > 2 && raw[2] != '=' {
			key := raw[1:2]
			if aliases[key] != "" && takesValue(key) {
				raw = raw[:2] + "=" + raw[2:]
			} else if aliases[key] != "" {
				o.flags[aliases[key]] = "true"
				raw = "-" + raw[2:]
				for len(raw) > 2 && raw[2] != '=' && aliases[raw[1:2]] != "" {
					if takesValue(raw[1:2]) {
						raw = raw[:2] + "=" + raw[2:]
						break
					}
					o.flags[aliases[raw[1:2]]] = "true"
					raw = "-" + raw[2:]
				}
			}
		}
		k, v, set := strings.Cut(strings.TrimLeft(raw, "-"), "=")
		if alias, ok := aliases[k]; ok {
			k = alias
		}
		if k == "block" && (o.command == "fwd" || o.command == "forward") {
			k = "bind"
		}
		switch k {
		case "color":
			if !set {
				i++
				if i == len(args) {
					return o, errors.New("--color requires a mode")
				}
				v = args[i]
			}
			if !slices.Contains([]string{"auto", "always", "never"}, v) {
				return o, errors.New("--color expects auto, always or never")
			}
		case "read-only", "help", "short", "quiet", "json", "trim", "unwrap", "all", "on", "off", "wrap", "focus", "interactive", "keep-open", "wait", "detached", "orphaned", "url-only", "progress", "recursive", "verbose", "fail-fast", "project", "dry-run", "force", "session-naming", "hooks":
			if !set {
				v = "true"
			}
			value, e := strconv.ParseBool(v)
			if e != nil {
				return o, fmt.Errorf("--%s expects true or false", k)
			}
			v = strconv.FormatBool(value)
		case "account", "client", "session", "block", "window", "cwd", "format", "label", "split", "ratio", "shell", "env", "args", "action", "origin", "before", "after", "index", "to", "for", "eval", "options", "subprotocol", "icon", "endpoint", "request", "columns", "rows", "direction", "host-label", "bind", "port", "agent", "remote", "local":
			if !set {
				i++
				if i == len(args) {
					return o, fmt.Errorf("--%s requires a value", k)
				}
				v = args[i]
			}
		default:
			return o, fmt.Errorf("unknown flag %s", raw)
		}
		if k == "env" {
			name, value, explicit := strings.Cut(v, "=")
			if !explicit {
				var ok bool
				if value, ok = os.LookupEnv(name); !ok {
					return o, fmt.Errorf("environment variable %s is unset", name)
				}
			}
			o.env[name] = value
		}
		if k == "local" || k == "remote" || k == "endpoint" || k == "agent" {
			o.repeated[k] = append(o.repeated[k], v)
		}
		o.flags[k] = v
	}

	switch o.command {
	case "session", "block", "window", "client", "api", "hosts", "skill":
		if len(o.args) == 0 {
			break
		}
		action := o.args[0]
		if action == "list" {
			action = "ls"
		}
		o.command += " " + action
		o.args = o.args[1:]
	}
	o.command = canonical(o.command)
	if !o.on("help") {
		if err := o.validateArgs(); err != nil {
			return o, err
		}
		if o.command == "cp" {
			// Resolve an scp-style label through the local directory before
			// applying any account selector to the chosen endpoint.
			for _, arg := range o.args {
				label, _, remote := copyPath(arg)
				if !remote || label == "" {
					continue
				}
				if name := o.flags["host-label"]; name != "" && !strings.EqualFold(name, label) {
					return o, errors.New("conflicting copy destinations")
				}
				o.flags["host-label"] = label
			}
		}
	}
	return o, nil
}

func (o options) validateArgs() error {
	spec, known := commands[o.topic()]
	if !known {
		return nil
	}
	n := len(o.args)
	usageError := func() error {
		return fmt.Errorf("expected rootplex %s", strings.TrimSpace(o.topic()+" "+spec.operands))
	}
	switch o.command {
	case "split", "run", "ls", "block ls", "window ls", "client ls", "hosts ls", "block types", "whoami", "keymap", "actions", "events", "capture", "version":
		if n > 0 || o.command == "run" && len(o.program) == 0 {
			return usageError()
		}
	case "send", "zoom", "resize", "attach", "new", "window new", "block inspect", "window inspect", "client inspect", "session inspect", "session move", "window move":
		if n > 1 {
			return usageError()
		}
	case "focus", "block focus", "window focus", "wait", "api describe", "block new":
		if n != 1 {
			return usageError()
		}
	case "block stream", "block call", "api call":
		if n < 1 || n > 2 {
			return usageError()
		}
	}
	if o.command == "capture" && !slices.Contains([]string{"", "text", "html", "vt"}, o.flags["format"]) {
		return errors.New("choose a capture format of text, html or vt")
	}
	if o.on("on") && o.on("off") {
		return errors.New("choose either --on or --off")
	}
	if o.command == "session move" || o.command == "window move" {
		positions := 0
		for _, k := range []string{"index", "before", "after"} {
			if o.flags[k] != "" {
				positions++
			}
		}
		if positions > 1 {
			return errors.New("choose one of --index, --before or --after")
		}
	}
	return nil
}

func Run(endpoint string, timeout time.Duration, args []string) error {
	o, e := parse(args)
	if e != nil {
		return e
	}
	if o.on("help") || o.command == "" || o.command == "help" {
		return Help(args)
	}
	if o.command == "completion" {
		if o.arg(0) == "candidates" {
			for _, name := range candidates(o.args[1:]) {
				fmt.Println(name)
			}
			return nil
		}
		if o.arg(0) == "" {
			return Help(args)
		}
		return completion(o.arg(0))
	}
	if o.command == "version" {
		if o.on("json") {
			return output(M{"version": version, "api_revision": revision})
		}
		fmt.Printf("rootplex %s (API revision %d)\n", version, revision)
		return nil
	}
	switch o.command {
	case "skill status", "skill setup", "skill show", "skill remove":
		return o.skill()
	}
	if o.offline() {
		return Help(args)
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	u, e := endpointURL(endpoint)
	if e != nil {
		return e
	}
	c := &client{endpoint: u.String(), timeout: timeout, options: o}
	if e = c.connectSelected(o.flags["host-label"]); e != nil {
		if c.conn != nil {
			c.conn.CloseNow()
		}
		return e
	}
	defer func() { c.conn.Close(websocket.StatusNormalClosure, "") }()
	return c.execute()
}

func (c *client) execute() error {
	switch c.command {
	case "attach":
		return c.attachTUI()
	case "whoami":
		v, e := c.call("server.whoami", nil)
		if e != nil {
			return e
		}
		status, e := c.call("server.status", nil)
		if e != nil {
			return e
		}
		for _, key := range []string{"pid", "instance_id", "host_id", "started_at", "api_revision", "exit_empty", "session_count", "tailscale"} {
			v[key] = status[key]
		}
		ver, e := c.call("server.version", nil)
		if e != nil {
			return e
		}
		v["rex_version"] = ver["rex_version"]
		v["endpoint"] = c.endpoint
		maps.Copy(v, envContext())
		return c.describe(v)
	case "api ls", "api describe", "api call":
		return c.api()
	case "hosts":
		c.command = "hosts ls"
		return c.list()
	case "hosts edit", "hosts remove", "hosts add", "hosts check":
		return c.hosts()
	case "resize":
		return c.resize()
	case "ls", "window ls", "block ls", "client ls", "hosts ls", "block types":
		return c.list()
	case "new", "window new", "run", "split", "block new":
		return c.newTerminal()
	case "send", "send-key", "capture", "block call", "block stream":
		return c.ioCommand()
	case "session inspect", "block inspect", "window inspect", "client inspect", "block rename", "window rename", "session rename", "window close", "block close", "kill", "session move", "window move":
		return c.resource()
	case "focus", "window focus", "block focus", "move", "swap", "zoom":
		return c.panes()
	case "events", "wait":
		return c.watch()
	case "open", "actions", "do", "keymap":
		return c.actions()
	case "cp":
		return c.copyFiles()
	case "fwd", "forward":
		return c.forward()
	default:
		return fmt.Errorf("unknown command %q, see rootplex help", c.command)
	}
}

func readJSON(arg string) (M, error) {
	if arg == "" {
		return M{}, nil
	}
	var b []byte
	var err error
	switch {
	case arg == "-":
		b, err = io.ReadAll(os.Stdin)
	case strings.HasPrefix(arg, "@"):
		b, err = os.ReadFile(arg[1:])
	default:
		b = []byte(arg)
	}
	if err != nil {
		return nil, err
	}
	var value M
	if err = json.Unmarshal(b, &value); err != nil || value == nil {
		return nil, errors.New("expected a JSON object")
	}
	return value, nil
}

func (c *client) api() error {
	method := c.arg(0)
	if c.command == "api call" {
		if method == "" || len(c.args) > 2 {
			return errors.New("usage: api call METHOD [JSON|@FILE|-]")
		}
		if err := c.checkDestination(method, nil); err != nil {
			return err
		}
		args, e := readJSON(c.arg(1))
		if e != nil {
			return e
		}
		if c.flags["session"] != "" {
			t, e := c.resolve(c.flags["session"], "session")
			if e != nil {
				return e
			}
			if str(args, "session_id") != "" && t["session_id"] != args["session_id"] {
				return errors.New("session_id conflicts with -s")
			}
			args["session_id"] = t["session_id"]
		}
		if sid := str(args, "session_id"); sid != "" && method != "session.attach" {
			if _, e = c.attach(sid); e != nil {
				return e
			}
		}
		value, e := c.call(method, args)
		if e != nil {
			return e
		}
		return output(value)
	}
	catalog, e := c.call("help.all", nil)
	if e != nil {
		return e
	}
	if c.command == "api ls" && c.on("json") {
		return output(catalog)
	}
	entries := slices.Clone(arr(catalog["methods"]))
	for _, b := range arr(catalog["block_types"]) {
		for _, v := range arr(obj(b)["methods"]) {
			m := maps.Clone(obj(v))
			m["name"] = str(obj(b), "creator") + "." + str(m, "name")
			entries = append(entries, m)
		}
	}
	for _, v := range entries {
		item := obj(v)
		if c.command == "api describe" {
			if item["name"] == method {
				return c.describe(item)
			}
			continue
		}
		if c.on("quiet") {
			fmt.Println(wire.DisplayLine(str(item, "name")))
		} else {
			fmt.Printf("%-48s %s\n", wire.DisplayLine(str(item, "name")), wire.DisplayLine(str(item, "description")))
		}
	}
	if c.command == "api describe" {
		return fmt.Errorf("unknown method %q", method)
	}
	return nil
}

func (c *client) list() error {
	kind, method := "session", "session.list"
	p := M{}
	switch c.command {
	case "window ls", "block ls":
		kind, _, _ = strings.Cut(c.command, " ")
		method = "session.view"
		if kind == "block" {
			method = "session.list_blocks"
		}
		if c.on("all") || !c.on("json") && c.flags["session"] == "" && c.flags["window"] == "" && envContext()["session_id"] == nil {
			all, e := c.call("session.list", nil)
			if e != nil {
				return e
			}
			items := []any{}
			for _, v := range arr(all["sessions"]) {
				sid := str(obj(v), "session_id")
				view, err := c.attach(sid)
				if err != nil {
					return err
				}
				r := view
				if kind == "block" {
					r, e = c.call(method, M{"session_id": sid})
					if e != nil {
						return e
					}
				}
				for i, item := range arr(r[kind+"s"]) {
					row := obj(item)
					row["session_id"] = sid
					if !c.on("json") {
						row["session_label"] = obj(v)["label"]
						row["index"] = i + 1
						if kind == "window" && item != nil {
							row["active"] = view["active_window_id"] == row["window_id"]
						}
					}
					items = append(items, item)
				}
			}
			return c.printList(kind, M{kind + "s": items})
		}
		sid, e := c.session()
		if e != nil {
			return e
		}
		p["session_id"] = sid
	case "client ls":
		kind, method = "client", "client.list"
		if s := c.flags["session"]; s != "" {
			t, e := c.resolve(s, "session")
			if e != nil {
				return e
			}
			p["session_id"] = t["session_id"]
		}
	case "hosts ls":
		kind, method = "host", "hosts.list"
	case "block types":
		kind, method = "creator", "block_creator.list"
	}
	result, e := c.call(method, p)
	if e != nil {
		return e
	}
	if kind == "block" && c.flags["window"] != "" {
		t, e := c.resolve(c.flags["window"], "window")
		if e != nil {
			return e
		}
		result["blocks"] = slices.DeleteFunc(arr(result["blocks"]), func(v any) bool { return obj(v)["window_id"] != t["window_id"] })
	}
	return c.printList(kind, result)
}
