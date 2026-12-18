package cli

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kitknox/rootplex/internal/wire"
)

// A server may return arbitrary text in labels and client metadata. Keep
// control characters out of human-readable tables.
func cell(v any) string {
	if v == nil || v == "" {
		return "-"
	}
	var s string
	switch v.(type) {
	case M, []any:
		b, _ := json.Marshal(v)
		s = string(b)
	default:
		s = fmt.Sprint(v)
	}
	return wire.DisplayLine(s)
}

func table() *tabwriter.Writer { return tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0) }

func (c *client) heading(line string) string {
	mode := c.flags["color"]
	if mode != "never" && mode != "always" && os.Getenv("TERM") != "dumb" && os.Getenv("NO_COLOR") == "" {
		if _, err := unix.IoctlGetWinsize(int(os.Stdout.Fd()), unix.TIOCGWINSZ); err == nil {
			mode = "always"
		}
	}
	if mode == "always" {
		return "\x1b[1;36m" + line + "\x1b[0m"
	}
	return line
}

func line(w *tabwriter.Writer, values ...any) {
	for i, v := range values {
		if i > 0 {
			fmt.Fprint(w, "\t")
		}
		fmt.Fprint(w, cell(v))
	}
	fmt.Fprintln(w)
}

func (c *client) short(id string) string {
	if c.on("short") && !c.on("quiet") && len(id) > 6 {
		return id[len(id)-6:]
	}
	return id
}

func windowBlocks(win M) []any {
	var blocks []any
	for _, layer := range arr(win["layers"]) {
		blocks = append(blocks, arr(obj(layer)["blocks"])...)
	}
	return blocks
}

func (c *client) printList(kind string, result M) error {
	if c.on("json") {
		return output(result)
	}
	var buf strings.Builder
	w := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0)
	rows := arr(result[kind+"s"])
	resourceRow := func(session any, values ...any) {
		if result["multiple_sessions"] == true {
			values = append([]any{session}, values...)
		}
		line(w, values...)
	}
	if !c.on("quiet") {
		switch kind {
		case "session":
			line(w, "LABEL", "ID")
		case "window":
			resourceRow("SESSION", "#", "LABEL", "ID", "BLOCKS", "ACTIVE")
		case "block":
			resourceRow("SESSION", "WINDOW", "ID", "FLAVOR", "LABEL", "PLACEMENT", "OWNER")
		case "client":
			line(w, "LABEL", "CLIENT", "KIND", "USER", "STATE", "ID")
		case "creator":
			line(w, "FLAVOR", "TITLE", "DESCRIPTION")
		case "host":
			line(w, "LABEL", "ENDPOINTS", "ID")
		}
	}
	for i, v := range rows {
		row := obj(v)
		id, label := str(row, kind+"_id"), str(row, "label")
		info := obj(row["info"])
		switch kind {
		case "client":
			if !c.on("all") && info["kind"] == "cli" {
				continue
			}
			label = str(info, "label")
		case "creator":
			id = str(row, "name")
		case "host":
			id = str(row, "id")
		}
		if c.on("quiet") {
			fmt.Println(wire.DisplayLine(id))
			continue
		}
		id = c.short(id)
		session := cmp.Or(str(row, "session_label"), str(result, "label"), c.flags["session"], c.short(str(row, "session_id")))
		switch kind {
		case "session":
			line(w, label, id)
		case "window":
			index := row["index"]
			if index == nil {
				index = i + 1
			}
			active := ""
			if row["active"] == true || row["window_id"] == result["active_window_id"] {
				active = "*"
			}
			resourceRow(session, index, label, id, len(windowBlocks(row)), active)
		case "block":
			resourceRow(session, row["index"], id, shortFlavor(str(row, "flavor")), label, row["placement"], c.short(str(row, "owner")))
		case "client":
			line(w, label, strings.TrimSpace(str(info, "name")+" "+str(info, "version")), info["kind"], obj(row["principal"])["display"], row["connection_state"], id)
		case "creator":
			for _, f := range arr(row["flavors"]) {
				flavor := obj(f)
				name := cmp.Or(str(flavor, "flavor"), id+"."+str(flavor, "name"))
				line(w, shortFlavor(name), flavor["title"], flavor["description"])
			}
		case "host":
			var addresses []string
			for _, v := range arr(row["endpoints"]) {
				addresses = append(addresses, cell(v))
			}
			line(w, label, strings.Join(addresses, ", "), id)
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if header, rest, ok := strings.Cut(buf.String(), "\n"); ok {
		_, err := fmt.Fprintln(os.Stdout, c.heading(header))
		if err != nil {
			return err
		}
		_, err = os.Stdout.WriteString(rest)
		return err
	}
	return nil
}

// Show nested session events directly. Avoid dumping arbitrary payloads
// in the default terminal output. The original envelope is available as JSON.
func (c *client) printEvent(event M) error {
	if c.on("json") {
		return output(event)
	}
	payload := obj(event["payload"])
	session := str(payload, "session_id")
	if event["type"] == "session_event" {
		event = obj(payload["event"])
		payload = obj(event["payload"])
	}
	if event["type"] == "session_created" {
		payload = obj(payload["session"])
		session = str(payload, "session_id")
	}
	parts := []string{time.Now().Format("15:04:05"), cell(event["type"])}
	if session != "" {
		parts = append(parts, "session "+c.short(session))
	}
	for _, key := range []string{"window_id", "block_id", "client_id"} {
		if id := str(payload, key); id != "" {
			parts = append(parts, strings.TrimSuffix(key, "_id")+" "+c.short(id))
		}
	}
	for _, key := range []string{"label", "name", "revision", "reason"} {
		if value, ok := payload[key]; ok {
			parts = append(parts, key+" "+cell(value))
		}
	}
	_, err := fmt.Fprintln(os.Stdout, wire.DisplayLine(strings.Join(parts, "  ")))
	return err
}

func (c *client) describe(m M) error {
	if c.on("json") {
		return output(m)
	}
	w := table()
	fields := func(row M, keys string) {
		for _, key := range strings.Fields(keys) {
			if row[key] != nil {
				label := strings.ReplaceAll(strings.TrimSuffix(key, "_id"), "_", " ")
				line(w, label, row[key])
			}
		}
	}
	switch c.command {
	case "whoami":
		fields(obj(m["principal"]), "display transport")
		fields(m, "account endpoint pid host_id instance_id started_at api_revision session_count exit_empty session_id window_id block_id client_id context_source inherited_block_id context_error")
		line(w, "version", m["rex_version"])
		line(w, "tailscale", obj(m["tailscale"])["state"])
	case "api describe":
		fmt.Println(cell(m["name"]))
		fmt.Println(cell(m["description"]))
		for _, key := range []string{"input_schema", "output_schema", "validation_notes", "request_example", "response_example"} {
			if item := m[key]; item != nil {
				fmt.Println("\n" + strings.ReplaceAll(key, "_", " "))
				if s, ok := item.(string); ok {
					fmt.Println(cell(s))
					continue
				}
				b, err := json.MarshalIndent(item, "", "  ")
				if err != nil {
					return err
				}
				fmt.Println(string(b))
			}
		}
	case "session inspect":
		fields(m, "session_id label active_window_id revision")
		line(w, "clients", len(arr(m["clients"])))
		if err := w.Flush(); err != nil {
			return err
		}
		return c.printList("window", m)
	case "window inspect":
		fields(m, "session_id window_id label focused_block_id zoomed_block_id")
		fmt.Fprintln(w)
		line(w, "BLOCK", "LABEL", "FLAVOR")
		for _, v := range windowBlocks(m) {
			b := obj(v)
			line(w, b["block_id"], b["label"], shortFlavor(str(b, "flavor")))
		}
	case "block inspect":
		fields(m, "session_id")
		block := maps.Clone(obj(m["block"]))
		if block != nil {
			block["flavor"] = shortFlavor(str(block, "flavor"))
			block["creator_name"] = strings.TrimPrefix(str(block, "creator_name"), wire.CreatorPrefix)
		}
		fields(block, "block_id label creator_name flavor host_id placement owner window_id")
		methods := obj(obj(m["api"])["methods"])
		fmt.Fprintln(w)
		line(w, "METHOD", "DESCRIPTION")
		for _, name := range slices.Sorted(maps.Keys(methods)) {
			line(w, name, obj(methods[name])["description"])
		}
	case "client inspect":
		cl := obj(m["client"])
		fields(cl, "client_id connected_at connection_state session_ids")
		fields(obj(cl["info"]), "name label kind platform version")
		fields(obj(cl["principal"]), "display transport")
		fmt.Fprintln(w)
		line(w, "ACTION", "TITLE")
		for _, a := range arr(m["actions"]) {
			line(w, obj(a)["name"], obj(a)["title"])
		}
	case "keymap":
		line(w, "KEY", "ACTION", "ARGS", "SOURCE")
		for _, b := range arr(m["bindings"]) {
			binding := obj(b)
			var sequence []string
			for _, key := range arr(binding["keys"]) {
				sequence = append(sequence, cell(key))
			}
			keys := cmp.Or(strings.Join(sequence, " "), str(binding, "key"))
			if mode := str(binding, "mode"); mode != "" {
				keys = mode + "/" + keys
			}
			line(w, keys, binding["action"], binding["args"], binding["source"])
		}
		if modes := arr(m["modes"]); len(modes) != 0 {
			fmt.Fprintln(w)
			line(w, "MODE", "EXCLUSIVE", "BLOCKED")
			for _, mode := range modes {
				row := obj(mode)
				line(w, row["name"], row["exclusive"], row["blocked"])
			}
		}
		for _, d := range arr(m["diagnostics"]) {
			line(w, obj(d)["severity"], obj(d)["message"])
		}
		fields(obj(m["config"]), "path generation")
	}
	return w.Flush()
}

func shortFlavor(name string) string {
	switch name {
	case wire.Terminal + ".shell", wire.Files + ".fs", wire.Onboarding + ".onboarding", wire.Tunnel + ".listen", wire.Tunnel + ".dial":
		return strings.TrimPrefix(name, wire.CreatorPrefix)
	}
	return name
}

func fullFlavor(name string) string {
	if shortFlavor(wire.CreatorPrefix+name) == name {
		return wire.CreatorPrefix + name
	}
	return name
}
