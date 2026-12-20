package cli

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/coder/websocket"

	"github.com/kitknox/rootplex/internal/wire"
)

func (o options) position(p M, direction string) error {
	switch direction {
	case "right", "left":
		p["direction"] = "horizontal"
	case "up", "down", "above", "below":
		p["direction"] = "vertical"
	default:
		return fmt.Errorf("unknown split direction %q", direction)
	}
	ratio, e := strconv.ParseFloat(strings.TrimSuffix(cmp.Or(o.flags["ratio"], "50"), "%"), 64)
	if e != nil || !(ratio > 0 && ratio < 100) {
		return errors.New("--ratio must be between 0 and 100")
	}
	if direction == "left" || direction == "up" || direction == "above" {
		p["side"] = "before"
		p["ratio"] = ratio / 100
	} else {
		p["side"] = "after"
		p["ratio"] = (100 - ratio) / 100
	}
	return nil
}

func (c *client) newTerminal() error {
	if c.command == "run" && len(c.program) == 0 {
		return errors.New("usage: run -- COMMAND...")
	}
	if len(c.args) > 1 {
		return errors.New("use -- before a command")
	}
	opts := M{}
	if len(c.program) > 0 {
		opts["command"] = c.program
	}
	if c.on("keep-open") {
		opts["exit"] = M{"on_completion": false}
	}
	if c.on("interactive") {
		opts["interactive"] = true
	}
	if len(c.env) > 0 {
		opts["env"] = c.env
	}
	for _, k := range []string{"cwd", "shell"} {
		put(opts, k, c.flags[k])
	}
	block := M{"flavor": terminal + ".shell", "options": opts}
	put(block, "label", c.flags["label"])
	p := M{"layout": M{"block": block}}
	method := "session.new_window"
	switch {
	case c.command == "new":
		method = "session.create"
		put(p, "window_label", c.flags["window"])
		p = M{"initial_windows": []M{p}}
		put(p, "label", c.arg(0))
	case c.command == "block new":
		method = "session.new_block"
		if c.arg(0) == "" {
			return errors.New("block flavor required")
		}
		options, e := readJSON(c.flags["options"])
		if e != nil {
			return e
		}
		sid, e := c.session()
		if e != nil {
			return e
		}
		p = M{"session_id": sid, "flavor": fullFlavor(c.arg(0)), "options": options}
		put(p, "label", c.flags["label"])
	case c.command == "split" || c.flags["split"] != "":
		method = "session.new_split"
		if e := c.position(p, cmp.Or(c.flags["split"], "right")); e != nil {
			return e
		}
		t, e := c.target("block", c.flags["block"])
		if e != nil {
			return e
		}
		p["session_id"], p["anchor_id"] = t["session_id"], t["block_id"]
		p["focus"] = c.flags["focus"] != "false"
	default:
		sid, e := c.session()
		if e != nil {
			return e
		}
		p["session_id"] = sid
		p["focus"] = c.flags["focus"] != "false"
		put(p, "window_label", c.arg(0))
	}
	r, e := c.call(method, p)
	if e != nil {
		return e
	}
	bid := str(r, "block_id")
	if ids := arr(r["block_ids"]); len(ids) > 0 {
		bid, _ = ids[0].(string)
	}
	if c.on("json") {
		if e = output(r); e != nil {
			return e
		}
	} else {
		id := bid
		if c.command == "new" {
			id = str(r, "session_id")
		}
		if c.command == "window new" {
			id = str(r, "window_id")
		}
		fmt.Println(wire.DisplayLine(id))
	}
	if c.on("wait") && bid != "" {
		return c.follow("block", bid, true)
	}
	return nil
}

func (c *client) ioCommand() error {
	query := c.flags["block"]
	if c.command == "block stream" {
		query = c.arg(0)
	}
	p, e := c.target("block", query)
	if e != nil {
		return e
	}
	switch c.command {
	case "send":
		var src io.Reader = os.Stdin
		if len(c.args) != 0 {
			src = strings.NewReader(c.arg(0))
		}
		if c.on("submit") {
			if c.revision < 35 {
				return errors.New("--submit requires API revision 35 or newer")
			}
			data, err := io.ReadAll(io.LimitReader(src, 1<<20))
			if err != nil {
				return err
			}
			text := strings.TrimSuffix(string(data), "\n")
			if len(text) < len(data) {
				text = strings.TrimSuffix(text, "\r")
			}
			if !utf8.ValidString(text) {
				return errors.New("submit requires UTF-8 text")
			}
			p["args"] = M{"parts": []M{{"paste": text}, {"key": "enter"}}}
			encoded, err := json.Marshal(p)
			if err != nil {
				return err
			}
			if len(encoded)+128 > c.messageLimit {
				return errors.New("text is too long to submit atomically")
			}
			_, err = c.call(terminal+".input", p)
			return err
		}
		return sendText(src, func(chunk string) error {
			p["args"] = M{"data": chunk}
			_, err := c.call(terminal+".write", p)
			return err
		})
	case "send-key":
		if len(c.args) == 0 {
			return errors.New("at least one key is required")
		}
		actions := []string{"press", "release"}
		if action := c.flags["action"]; action != "" {
			actions = []string{action}
		}
		for _, key := range c.args {
			for _, action := range actions {
				p["key"] = keyEvent(key, action)
				if _, e = c.call("client.key", p); e != nil {
					return e
				}
			}
		}
	case "capture":
		p["args"] = M{"format": cmp.Or(c.flags["format"], "text"), "trim": c.on("trim"), "unwrap": c.on("unwrap"), "max_bytes": 1 << 19}
		r, e := c.call(terminal+".format", p)
		if e != nil {
			return e
		}
		var content strings.Builder
		content.WriteString(str(r, "content"))
		for r["id"] != nil && r["eof"] != true {
			p["args"] = M{"id": r["id"], "offset": content.Len(), "max_bytes": 1 << 19}
			r, e = c.call(terminal+".blob_read", p)
			if e != nil {
				return e
			}
			if str(r, "data") == "" && r["eof"] != true {
				return errors.New("incomplete terminal capture")
			}
			content.WriteString(str(r, "data"))
		}
		text := content.String()
		if c.on("trim") {
			text = strings.TrimRight(text, "\r\n")
		}
		if !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		_, e = fmt.Fprint(os.Stdout, text)
		return e
	case "block call":
		if c.arg(0) == "" {
			return errors.New("block method required")
		}
		args, e := readJSON(c.arg(1))
		if e != nil {
			return e
		}
		p["method"], p["args"] = c.arg(0), args
		r, e := c.call("block.method", p)
		if e != nil {
			return e
		}
		return output(r)
	case "block stream":
		protocol := cmp.Or(c.flags["subprotocol"], wire.TerminalStream)
		p["data_ref_id"] = cmp.Or(c.arg(1), "terminal")
		p["subprotocol"] = protocol
		r, e := c.call("data.connect", p)
		if e != nil {
			return e
		}
		ws, e := c.data(str(r, "ticket"), protocol)
		if e != nil {
			return e
		}
		defer ws.CloseNow()
		for {
			_, payload, e := ws.Read(context.Background())
			if status := websocket.CloseStatus(e); status == 1000 || status == 4000 {
				return nil
			}
			if e != nil {
				return e
			}
			if _, e = os.Stdout.Write(payload); e != nil {
				return e
			}
		}
	}
	return e
}

// A JSON string may expand by up to 6x. Leave room for the control envelope
// and keep each UTF-8 sequence intact across reads from a pipe.
func sendText(src io.Reader, send func(string) error) error {
	const limit = 128 << 10
	r := bufio.NewReaderSize(src, limit)
	for {
		if _, err := r.Peek(1); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		b, _ := r.Peek(r.Buffered())
		n := len(b)
		for n > 0 && !utf8.RuneStart(b[n-1]) && len(b)-n < utf8.UTFMax {
			n--
		}
		if n > 0 && !utf8.FullRune(b[n-1:]) {
			n--
		} else {
			n = len(b)
		}
		if n == 0 {
			ch, _, err := r.ReadRune()
			if err != nil {
				return err
			}
			if err = send(string(ch)); err != nil {
				return err
			}
			continue
		}
		if err := send(string(b[:n])); err != nil {
			return err
		}
		r.Discard(n)
	}
}

func (c *client) panes() error {
	name := c.arg(0)
	var p M
	var e error
	var method string
	switch c.command {
	case "focus", "block focus", "window focus":
		switch {
		case name == "next" || name == "prev" || name == "previous":
			if name == "prev" {
				name = "previous"
			}
			which := "pane"
			if c.command == "window focus" {
				which = "window"
			}
			method = "session.focus_" + name + "_" + which
		case c.command != "window focus" && slices.Contains([]string{"left", "right", "up", "down"}, name):
			method = "session.focus_direction"
		}
		if method != "" {
			sid, err := c.session()
			if err != nil {
				return err
			}
			p = M{"session_id": sid, "wrap": c.on("wrap")}
			if method == "session.focus_direction" {
				p["direction"] = name
			}
		} else {
			kinds := []string{"block", "window"}
			if c.command != "focus" {
				kinds = []string{strings.Fields(c.command)[0]}
			}
			t, err := c.resolve(name, kinds...)
			if err != nil {
				return err
			}
			kind := str(t, "kind")
			_, e = c.attach(str(t, "session_id"))
			method = "session.focus_" + kind
			p = M{"session_id": t["session_id"], kind + "_id": t[kind+"_id"]}
		}
	case "zoom":
		method = "session.zoom_block"
		p, e = c.target("block", cmp.Or(name, c.flags["block"]))
		if e != nil {
			return e
		}
		if c.on("on") || c.on("off") {
			p["zoom"] = c.on("on")
		}
	case "swap", "move":
		if len(c.args) < 2 || len(c.args) > 3 || c.command == "swap" && len(c.args) != 2 {
			return errors.New("specify the blocks and placement")
		}
		other, err := c.resolve(c.args[len(c.args)-1], "block")
		if err != nil {
			return err
		}
		if c.command == "move" && len(c.args) == 2 {
			name = ""
		}
		p, e = c.target("block", name)
		if e != nil {
			return e
		}
		if p["session_id"] != other["session_id"] {
			return errors.New("blocks are in different sessions")
		}
		if c.command == "swap" {
			method = "session.swap_blocks"
			p["other_block_id"] = other["block_id"]
		} else {
			method = "session.move_block"
			p["anchor_block_id"] = other["block_id"]
			e = c.position(p, c.args[len(c.args)-2])
		}
	}
	if e != nil {
		return e
	}
	_, e = c.call(method, p)
	return e
}
