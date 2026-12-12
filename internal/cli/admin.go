package cli

import (
	"time"

	"github.com/coder/websocket"
)

// AdminCall uses one control connection for a server management request.
func AdminCall(endpoint, hostLabel, account string, timeout time.Duration, method string, args M) (M, error) {
	return AdminCallWithPayload(endpoint, hostLabel, account, timeout, method, func() (M, error) { return args, nil })
}

// AdminCallWithPayload waits until the destination has been resolved and
// checked before reading sensitive input, including from standard input.
func AdminCallWithPayload(endpoint, hostLabel, account string, timeout time.Duration, method string, read func() (M, error)) (M, error) {
	c := &client{endpoint: endpoint, timeout: timeout, options: options{flags: map[string]string{"account": account}}}
	defer func() {
		if c.conn != nil {
			c.conn.Close(websocket.StatusNormalClosure, "")
		}
	}()
	if err := c.connectSelected(hostLabel); err != nil {
		return nil, err
	}
	if err := c.checkDestination(method, nil); err != nil {
		return nil, err
	}
	args, err := read()
	if err != nil {
		return nil, err
	}
	return c.call(method, args)
}
