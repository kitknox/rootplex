package cli

import (
	"errors"
	"strconv"
)

// divider locates the nearest split containing the target. Resize takes one
// block ID from either side, even when that side is itself a split.
func divider(node M, bid, direction string) (M, bool) {
	split := obj(node["split"])
	if split == nil {
		return nil, str(node, "block_id") == bid
	}
	for _, side := range []string{"before", "after"} {
		if r, found := divider(obj(split[side]), bid, direction); found {
			if r != nil || direction != "" && split["direction"] != direction {
				return r, true
			}
			other := "after"
			if side == "after" {
				other = "before"
			}
			peer := obj(split[other])
			for obj(peer["split"]) != nil {
				peer = obj(obj(peer["split"])[side])
			}
			return M{"direction": split["direction"], side + "_block_id": bid, other + "_block_id": peer["block_id"]}, true
		}
	}
	return nil, false
}

func (c *client) resize() error {
	query := c.arg(0)
	if query == "" {
		query = c.flags["block"]
	}
	p, e := c.target("block", query)
	if e != nil {
		return e
	}
	if c.flags["columns"] != "" || c.flags["rows"] != "" {
		args := M{}
		for _, k := range []string{"columns", "rows"} {
			n, e := strconv.Atoi(c.flags[k])
			if e != nil || n <= 0 || n > 65535 {
				return errors.New("provide --columns and --rows in the range 1–65535")
			}
			args[k] = n
		}
		p["args"] = args
		_, e = c.call(terminal+".resize", p)
		return e
	}
	params := M{}
	if e = c.position(params, "left"); e != nil {
		return e
	}
	ratio := params["ratio"].(float64)
	view, e := c.call("session.view", M{"session_id": p["session_id"]})
	if e != nil {
		return e
	}
	for _, win := range arr(view["windows"]) {
		for _, l := range arr(obj(win)["layers"]) {
			r, _ := divider(obj(obj(l)["layout"]), str(p, "block_id"), c.flags["direction"])
			if r == nil {
				continue
			}
			if r["after_block_id"] == p["block_id"] {
				ratio = 1 - ratio
			}
			r["ratio"] = ratio
			r["session_id"] = p["session_id"]
			_, e = c.call("session.resize_pane", r)
			return e
		}
	}
	return errors.New("block has no matching split")
}
