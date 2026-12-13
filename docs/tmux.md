# tmux compatibility

The optional Go frontend accepts the official tmux executable on a local
Unix socket. It can also speak control mode on standard input and output.
Both paths operate on sessions held by the selected server. A split, key
press, resize, or close is visible to other clients of that server.
Detaching leaves applications running.

## Build

```sh
make tmux                         # .build/rootplex-tmux
make TAGS=tmux                    # ./rootplex
make full                         # .build/rootplex-full with tmux, Tailscale and Tailcat
```

The examples below use `make TAGS=tmux`. The tag adds no Go modules. The
default build omits the frontend. Even a tagged server opens a tmux socket
only when you ask for one. The frontend needs no tmux executable to run.
Use the executable for the native commands in these examples.

## Start a server with both protocols

Choose two separate socket paths. The server keeps its regular API socket,
and the following command adds the second socket for tmux.

```sh
front="$HOME/.rootplex/tmux.sock"
./rootplex -S rootplex server start --tmux-socket "$front"
tmux -N -S "$front" new-session -d -s work -n editor
tmux -N -S "$front" list-sessions
tmux -N -S "$front" attach-session -t work
```

`server run` accepts the same flag for a foreground process. Use an
absolute path in a private directory. The socket has mode 0600 and the
listener checks the connecting process's user ID. A connection gives
shell access to the selected backend. The listener refuses to replace an
existing socket. The client's `-N` prevents it from starting a separate
daemon if the socket is missing.

Interactive attach uses [the rootplex TUI](attach.md). Press **Ctrl-B**
then **d** to detach, **%** to split or **?** for help. Mouse input and
window size changes use the attaching terminal. Attach from outside the
target session to avoid feeding the display back into itself.

## Add a listener to a running server

Leave this process running while native clients are connected. The backend
can be an ordinary build without the tag.

```sh
./rootplex -S rootplex tmux serve --socket "$HOME/.rootplex/tmux.sock"
```

To chain through the other local server, use a separate socket and select
its existing endpoint with `-S rex`.

```sh
./rootplex -S rex tmux serve --socket "$HOME/.rootplex/upstream.sock"
```

Run these from another terminal, substituting a session name from the list.

```sh
front="$HOME/.rootplex/upstream.sock"
tmux -N -S "$front" ls
tmux -N -S "$front" attach -t work
tmux -N -S "$front" -CC attach -t work
```

The proxy resolves the normal rootplex server selection. Put that selector
before `tmux`. The official client's `-S` takes the path to the frontend.
Without `--socket`, `tmux serve` uses `tmux.sock` in the rootplex state
directory. Ctrl-C stops the listener and disconnects its clients. The
downstream server and its sessions remain available.

## Control mode

Use `-CC` in a terminal that handles the tmux control-mode DCS. Use `-C`
for a plain line-oriented stream. The listener supports both modes. A
launcher can also connect directly without a listener or tmux executable.

```sh
./rootplex -S rootplex tmux -CC new-session -A -s work
./rootplex -S rex tmux -CC attach -t work
printf '%s\n' "display-message -p '#{version}'" detach-client |
  ./rootplex -S rootplex tmux -C attach -t work
```

Each direct invocation has its own namespace. Use the socket when clients
need to share numeric IDs, options, paste buffers or client targeting.

### Versions and feature selection

* The native transport supports protocol 8. The minimum supported client
  is 3.2a, the version packaged for [Ubuntu 22.04 LTS](https://packages.ubuntu.com/jammy/tmux).
  The tested clients on macOS are 3.2a, 3.3a, 3.4, 3.5a, 3.6a, 3.7c and 3.8.
  The tagged build also cross-compiles for Linux amd64. Native Linux
  runtime testing is still pending.
* `tmux -V` reports the local executable. Query the frontend with
  `tmux -N -S "$front" display-message -p '#{version}'`. It returns
  `3.4` regardless of the executable or the downstream server.
* The profile lets clients request per-window sizes with
  `refresh-client -C @0:120x40`. It avoids assuming later clipboard,
  terminal report and private mode behavior. The profile describes
  client-facing capabilities and does not imply complete tmux emulation.
* Layouts use the classic checksum and split tree until a client sends
  `refresh-client -f new-layouts`. That client then receives JSON version
  2 layouts, including floating panes. Enabling flow control alone
  preserves the existing terminal dimensions.
* Size requests belong to each control client. A newly attached viewer
  inherits the running grid until it supplies a size. Setting
  `refresh-client -f ignore-size` releases its size claims.

### Supported workflows and limits

The frontend translates session, window and pane listing, creation,
selection, renaming, closing, splitting, joining, moving, swapping,
zooming and resizing. It also supports pane input, history and screen
capture, format queries, paste buffers, and a subset of options. Run
`tmux -N -S "$front" list-commands` to inspect the available command names.
Some commands support a subset of flags.

Control streams include guarded replies, output, layout and focus changes,
format subscriptions, pause and continue, extended output and exit
acknowledgement. Captures use the terminal snapshot and live PTY stream.
History uses physical row numbers before soft-wrapped rows are joined.
Use `capture-pane -a -p` for the saved screen while a full-screen program
is active and `capture-pane -P -p` for a partial terminal sequence.
Only terminal blocks appear as panes.

Use `list-clients -F '#{client_name}'` to find a connection.
`detach-client -a -t NAME` keeps that client and detaches the others
across the listener. To detach one session's clients, use
`detach-client -s SESSION`.

IDs are stable for a listener's lifetime. Window indexes are contiguous.
Options and buffers belong to the listener and disappear when it stops.
Changing an option does not reconfigure the interactive TUI. Custom layout
resizing requires a matching split tree. `split-window -f` spans the
window. Full-size moves and joins into a multi-pane window are unsupported.
Grouped sessions, linked windows,
arbitrary binary keystrokes, the tmux configuration language, shell jobs in
formats, hooks and plugins are outside this interface. Session lifetime
follows the backend, including its handling of an empty window or session.

## Verify a client

```sh
make test TAGS=tmux
ROOTPLEX_TEST_TMUX=/path/to/tmux make e2e TAGS=tmux
```

Tests use private homes, sockets and PTYs. They exercise the real client
handshake, interactive resize and detach, a control-mode launch sequence,
and a standalone proxy. Native tests search `PATH` when the variable is
unset and skip when no tmux executable is available.
