package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"time"
)

func (c *client) preview(p M) error {
	if c.arg(0) == "" || len(c.args) > 1 {
		return errors.New("preview requires a file or action")
	}
	if p["client_id"] == nil {
		id, err := c.singleApp(str(p, "session_id"))
		if err != nil {
			return err
		}
		p["client_id"] = id
	}
	op := c.arg(0)
	a := M{}
	for _, k := range []string{"id", "heading", "line", "lines", "comment", "text"} {
		if v := c.flags[k]; v != "" {
			a[k] = v
		}
	}
	switch op {
	case "list", "focus", "reload", "scroll", "highlight", "close", "annotations", "comment", "reply", "resolve", "reopen":
	default:
		path, err := filepath.Abs(op)
		if err != nil {
			return err
		}
		op = "open"
		a["path"] = path
		placement := c.flags["split"]
		if c.on("float") {
			if placement != "" {
				return errors.New("choose --float or --split")
			}
			placement = "floating"
		}
		switch placement {
		case "below":
			placement = "down"
		case "above":
			placement = "up"
		case "", "down", "up", "left", "right", "floating":
		default:
			return errors.New("unknown preview placement")
		}
		if placement != "" {
			a["placement"] = placement
		}
	}
	if (c.on("watch") || c.on("open")) && op != "annotations" {
		return errors.New("--watch and --open require annotations")
	}
	if c.on("open") {
		a["status"] = "open"
	}
	p["action"] = "client.preview." + op
	p["args"] = a
	var previous []byte
	for {
		r, err := c.call("client.perform", p)
		if err != nil {
			return err
		}
		if c.on("watch") {
			id := str(obj(r["result"]), "id")
			if id == "" || a["id"] != nil && a["id"] != id {
				return errors.New("preview watch lost its pane")
			}
			a["id"] = id
		}
		data, err := json.Marshal(r["result"])
		if err != nil {
			return err
		}
		if !bytes.Equal(data, previous) {
			if err := output(r["result"]); err != nil {
				return err
			}
			previous = data
		}
		if !c.on("watch") {
			return nil
		}
		time.Sleep(time.Second)
	}
}
