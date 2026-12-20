package cli

import (
	"errors"

	"github.com/kitknox/rootplex/internal/tui"
)

func (c *client) attachTUI() error {
	query := c.flags["session"]
	if len(c.args) > 1 || len(c.args) > 0 && query != "" {
		return errors.New("select a single session by label or ID")
	}
	if query == "" {
		query = c.arg(0)
	}
	var id string
	if query != "" {
		target, err := c.resolve(query, "session")
		if err != nil {
			return err
		}
		id = str(target, "session_id")
	} else {
		r, err := c.call("session.list", nil)
		if err != nil {
			return err
		}
		list := arr(r["sessions"])
		if len(list) == 0 {
			return errors.New("there are no sessions to attach to. Create one with rootplex new")
		}
		id = str(obj(list[0]), "session_id")
	}
	return tui.Run(c.conn, id, c.timeout, c.on("read-only"), c.dial, envContext(), c.revision)
}
