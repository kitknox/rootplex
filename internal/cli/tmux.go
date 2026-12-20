//go:build tmux

package cli

import (
	"context"
	"strings"
	"time"

	ws "github.com/coder/websocket"
)

func init() {
	descriptions["tmux-socket"] = "PATH Accept tmux clients on a separate private Unix socket"
	for _, name := range []string{"server start", "server run"} {
		spec := commands[name]
		spec.flags += " tmux-socket"
		commands[name] = spec
	}
	usage = strings.Replace(usage, "  use [NAME", "  tmux [-C|-CC] [COMMAND]         Use control mode or serve a tmux socket\n  use [NAME", 1)
	commands["tmux"] = commandInfo{
		operands: "[-C|-CC] [COMMAND ...] | serve [--socket PATH]",
		summary: "Run a tmux command, open a control stream or serve a private Unix socket.\n" +
			"Put server selectors before tmux, for example rootplex -S rootplex tmux -CC attach.\n" +
			"Use server run --tmux-socket PATH for an integrated listener.",
	}
}

// OpenPeer resolves the same host labels and login accounts as the CLI.
// The caller owns the control socket and each data connection it opens.
func OpenPeer(endpoint, label, account string, timeout time.Duration) (*ws.Conn, func(context.Context, string, string) (*ws.Conn, error), int, error) {
	c := &client{endpoint: endpoint, timeout: timeout, options: options{command: "attach", flags: map[string]string{"account": account}}}
	if err := c.connectSelected(label); err != nil {
		if c.conn != nil {
			c.conn.CloseNow()
		}
		return nil, nil, 0, err
	}
	c.conn.SetReadLimit(32 << 20)
	return c.conn, c.dial, c.revision, nil
}

func LocalContext() M { return envContext() }
