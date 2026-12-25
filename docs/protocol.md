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

Revision 57 of the Rex-compatible WebSocket API has 84 control methods and
27 built-in block methods. Discovery reflects local-only permissions, enabled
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

## Rex compatibility

The server negotiates revisions 0 through 57. The CLI, interactive client and
rootshell offer 31 through 57 on every connection. Use the welcome's
`api_revision` for requests, including after reconnecting. A future server can
report a larger `api_server_revision` while selecting 57. Discovery describes
the current API, and optional methods still depend on the installed creators.

| Revision | Client-visible change |
| --- | --- |
| 31–32 | Use the boolean `undoable` to retain a closed pane, window or session for one minute. |
| 33 | Use `undoable_for_secs` for those closes. Zero closes immediately. An attached client can request up to ten minutes. |
| 35 | Terminal `input` validates and queues a list of text, paste and key parts together. `rootplex send --submit` uses paste then Enter and requires this revision. |
| 36 | Placed block descriptions, lists and targets include their layer. Creation and close events include creator, flavor and label. Close events also give a reason. |
| 37 | Terminal `format.area` accepts inclusive `from` and `to` points or `"cursor"`. Use active, screen or history coordinates and optional `rectangle`. |
| 44 | Local `server.plugin_restart` reloads executable manifests. Rootplex starts a process per call and retains block state. Status and creator generations let clients refresh after plugin changes. |
| 45–46 | Rootplex rejects remote block placement. It accepts decimal `channel_nonce` on `data.connect` from 46, with the full nonzero UInt64 range. |
| 47 | A flavor or block can advertise a terminal UI. Use `block.method` with the short renderer method so the server selects its creator. |
| 49 | Terminal drops accept files and directories. Exchange each returned ref once through `data.connect` for a bytes stream, send one complete tar with one matching root, then half-close. Rootplex stages items in private temporary directories and pastes quoted paths in order after the entire batch succeeds. |
| 57 | Trusted resume records may report the verified executable path for a bare command. Rootplex conservatively omits this optional field on earlier connections. |

The existing terminal WebSocket subprotocol, snapshot, resize, theme, child
exit and exact-offset resume framing remain in use. Rootplex keeps its own
`server.rex` and simulator metadata. It does not advertise an audio device or
interactive filesystem browser. The transfer-only fs flavor still supports
upload and download. Microphone and speaker backends, persistent
plugin supervisors, device policy enforcement, network plugins, Tailscale
outbound proxying, alternative carriers and server-to-server forwarding
(including forwarded identities and issued tickets) require separate services
that rootplex does not provide. Use the normal connection to each host.

An unclaimed drop reference expires after one minute without batch activity.
A ticket issued by `data.connect` has its own fixed expiry. The temporary
storage budget is shared across the batch and capped at one TiB. Rootplex
leaves ten percent of initial free space, up to one GiB, as headroom.
It checks known sizes up front and accounts for actual archive entries
during extraction, including folders and files whose size was omitted.

### Wheel shortcuts

Rootplex extends `client.key` with `wheel_up`, `wheel_down`, `wheel_left` and
`wheel_right` for [wheel shortcuts](lua.md#mouse-wheel-and-trackpad-scrolling).
Check support on each connection, including after reconnecting. Call `help.all`,
find the entry named `client.key` in `methods`, and check that
`input_schema.properties.key.properties.key.enum` lists the direction you
intend to send. If discovery fails or the name is absent, keep normal scrolling.
The API revision alone cannot establish support. Older servers can also
return unknown bindings supplied in `client.keymap` defaults or overrides.

For a matching binding that forwards a step to Lua, send a `client.key` press
with the modifiers and the `block_id` under the pointer. If no handler consumes
it, the server returns `handled: false`. The server never forwards a wheel key
to the program. Use a `block.event` wheel event with pointer coordinates for
ordinary scrolling.

## Terminal theme updates

Clients send their preferred foreground, background, cursor, palette and
light or dark scheme with the terminal block’s `set_theme` method. Rootplex
stores each client’s preference. The owner’s theme applies while the block
has an owner. An unowned block accepts changes from any client.

A program in the pane can enable color scheme reports with `CSI ? 2031 h`
and disable them with `CSI ? 2031 l`. After applying changed colors or a
changed scheme, rootplex sends `CSI ? 997 ; 1 n` for dark or `CSI ? 997 ; 2 n`
for light to subscribers. The spaces here separate sequence components.

The same scheme can appear twice, for example when switching between two
dark themes. On each report, query the colors the program uses, such as
OSC 10 for the default foreground and OSC 11 for the default background.
See [terminal identity for new panes](server.md#terminal-identity-for-new-panes)
if Codex reads colors at startup but misses later changes.
