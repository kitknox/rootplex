package cli

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/coder/websocket"
)

func (c *client) hosts() error {
	result, err := c.call("hosts.list", nil)
	if err != nil {
		return err
	}
	var match M
	for _, entry := range arr(result["hosts"]) {
		host := obj(entry)
		if strings.EqualFold(str(host, "label"), c.arg(0)) {
			match = host
		}
	}
	switch c.command {
	case "hosts check":
		names := slices.Clone(c.args)
		if len(names) == 0 {
			for _, entry := range arr(result["hosts"]) {
				names = append(names, str(obj(entry), "label"))
			}
		}
		results := []M{}
		var failures []error
		for _, label := range names {
			row := M{"label": label}
			// Each named host is looked up on the same original server.
			probe := &client{endpoint: c.endpoint, timeout: c.timeout}
			e := probe.connect()
			if e == nil {
				e = probe.useHost(label)
			}
			if probe.conn != nil {
				probe.conn.Close(websocket.StatusNormalClosure, "")
			}
			row["reachable"] = e == nil
			if e != nil {
				row["error"] = e.Error()
				failures = append(failures, e)
			} else {
				row["endpoint"] = probe.endpoint
			}
			results = append(results, row)
		}
		if err := output(M{"hosts": results}); err != nil {
			return err
		}
		return errors.Join(failures...)
	case "hosts add":
		if len(c.args) < 2 {
			return errors.New("usage: hosts add LABEL ENDPOINT...")
		}
		if match != nil {
			return errors.New("host already exists")
		}
		match = M{"label": c.arg(0), "endpoints": c.args[1:]}
	case "hosts remove", "hosts edit":
		if len(c.args) != 1 {
			return errors.New("expected one host label")
		}
		if match == nil {
			return fmt.Errorf("unknown host %q", c.arg(0))
		}
		if c.command == "hosts remove" {
			r, e := c.call("hosts.remove", M{"id": match["id"]})
			if e != nil {
				return e
			}
			if c.on("json") {
				return output(r)
			}
			return nil
		}
		put(match, "label", c.flags["label"])
		if endpoints := c.repeated["endpoint"]; len(endpoints) > 0 {
			match["endpoints"] = endpoints
		}
	}
	if icon, ok := c.flags["icon"]; ok {
		match["icon"] = icon
	}
	resp, err := c.call("hosts.put", M{"host": match})
	if err != nil {
		return err
	}
	if c.on("json") {
		return output(resp)
	}
	return nil
}
