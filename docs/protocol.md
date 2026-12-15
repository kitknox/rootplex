# Architecture and WebSocket API

The server manages each session's windows, splits and floating panes. Each
terminal pane has its own pseudoterminal (PTY) and libghostty-vt screen.
When a client attaches, it receives a snapshot of the screen followed by
live output.

See the [architecture diagram](../README.md#architecture) for how clients connect to the server.

The CLI and custom clients can use the [JSON/WebSocket API](#protocol) directly.
rootshell can use the default rootplex socket locally or
[HTTPS over Tailscale](networking.md#rootshell-over-tailscale) remotely.
[Rex mode](networking.md#rex-mode) adds the separate Rex socket and
optionally an HTTP listener on the tailnet. The [tmux frontend](tmux.md) translates
native tmux commands and control mode requests into API calls. You can use
tmux with Rex mode turned off.

## Protocol

Revision 31 of the Rex-compatible WebSocket API has 83 control methods and
25 built-in block methods. Discovery reflects local-only permissions, enabled
creators and registered plugins. Optional transport operations require their
build tags.

```sh
rootplex api list
rootplex api describe session.bootstrap
rootplex api call session.list '{}'
curl --unix-socket "$HOME/Library/Application Support/rootplex/server.sock" http://localhost/llms.txt
```

Use `/api/help` for machine-readable schemas and `/llms.html` for a browsable
guide. The control connection at `/api/control` carries JSON requests,
responses and ordered events. Clients redeem short-lived tickets at
`/api/data` for terminal or byte streams.

A terminal subscription takes its snapshot and registers the live output
callback under the same lock. The binary welcome precedes the native
`GHOSTSNP` bytes. The remainder carries PTY output and nonce-tagged terminal
messages. After a disconnect, resume with the exact cumulative number of
binary payload bytes received after the welcome, including snapshot bytes.
Keep the parser state and the offset together. If the token expired, the
counts disagree or the queued output overflowed, start with a new ticket
and snapshot.
