package cli

import (
	"time"

	"github.com/coder/websocket"
)

// AdminCall uses one control connection for a server management request.
func AdminCall(endpoint, hostLabel, account string, timeout time.Duration, method string, args M) (M, error) {
	c := &client{endpoint: endpoint, timeout: timeout, options: options{flags: map[string]string{}}}
	defer func() {
		if c.conn != nil {
			c.conn.Close(websocket.StatusNormalClosure, "")
		}
	}()
	if hostLabel == "" {
		c.flags["account"] = account
	}
	if err := c.connect(); err != nil {
		return nil, err
	}
	if hostLabel != "" {
		c.flags["account"] = account
		if err := c.useHost(hostLabel); err != nil {
			return nil, err
		}
	}
	return c.call(method, args)
}
