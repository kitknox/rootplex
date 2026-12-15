# rootplex

rootplex is an open-source workspace server and terminal multiplexer written in
Go. Built for [rootshell](https://github.com/kitknox/rootshell), it supports
both the tmux protocol and a Rex-compatible WebSocket API. Clients using
either protocol can share the same live sessions.

Start a session from the rootplex CLI, attach in rootshell and open the same
window in iTerm2 using tmux control mode. You can even join from an iPad
using Rex over Tailscale. Split a pane in one client and the others see the
new layout. Detach them all and your programs keep running on the server.

## Architecture

The server manages each session's windows, splits and floating panes. Each
terminal pane has its own pseudoterminal (PTY) and libghostty-vt screen.
When a client attaches, it receives a snapshot of the screen followed by
live output.

```mermaid
flowchart TD
    rex("rootshell and Rex") --> listeners["Optional Rex listeners"]
    cli("CLI and API clients") --> socket["Default Unix socket"]
    tmux("tmux and iTerm2") --> frontend["Optional tmux frontend"]

    listeners --> api["rootplex server<br/>WebSocket API"]
    socket --> api
    frontend --> api
    api --> sessions["Shared sessions<br/>Windows and layouts"]
    sessions --> terminals["Terminal panes<br/>PTY and libghostty-vt"]
    sessions --> blocks["Other blocks<br/>Files, tunnels and plugins"]

    classDef client fill:#e0f2fe,stroke:#0284c7,color:#0c4a6e
    classDef core fill:#115e59,stroke:#14b8a6,color:#ffffff
    class rex,cli,tmux client
    class api,sessions core
```

The CLI and custom clients can use the [JSON/WebSocket API](#protocol) directly.
[Rex mode](#connect-rex-and-rootshell) adds a listener on the socket that
rootshell and Rex expect. The [tmux frontend](#connect-tmux-clients) translates
native tmux commands and control mode requests into API calls. You can use
tmux with Rex mode turned off.

The [networking guide](docs/networking.md) covers SSH, Tailscale, device
pairing, file transfers and connection forwarding. To extend the server, use
[Lua actions and event handlers](docs/lua.md) or [executable block plugins](docs/plugins.md).

## Install

Prebuilt releases include the full feature set (local server, CLI, Tailscale,
Tailcat pairing, and tmux compatibility) for macOS (`arm64`, `amd64`) and Linux
(`amd64`, `arm64`).

### Homebrew (macOS and Linux)

```sh
brew install kitknox/rootplex/rootplex
```

### Install script (macOS and Linux)

Downloads the latest release archive, verifies its SHA-256 checksum against
`SHA256SUMS`, and installs `rootplex` into `/usr/local/bin` (or `~/.local/bin`
if `/usr/local/bin` is not writable):

```sh
curl -fsSL https://raw.githubusercontent.com/kitknox/rootplex/main/scripts/install.sh | sh
```

To pin a version or choose a custom directory:

```sh
curl -fsSL https://raw.githubusercontent.com/kitknox/rootplex/main/scripts/install.sh | sh -s -- --version v0.1.0 --dir "$HOME/.local/bin"
```

### Debian / Ubuntu (APT)

```sh
curl -fsSL https://kitknox.github.io/rootplex/gpg.key | sudo gpg --dearmor -o /usr/share/keyrings/rootplex.gpg
echo "deb [signed-by=/usr/share/keyrings/rootplex.gpg] https://kitknox.github.io/rootplex/apt stable main" | sudo tee /etc/apt/sources.list.d/rootplex.list
sudo apt update && sudo apt install rootplex
```

### Fedora / RHEL / openSUSE (DNF / YUM)

```sh
sudo curl -fsSL https://kitknox.github.io/rootplex/rootplex.repo -o /etc/yum.repos.d/rootplex.repo
sudo dnf install rootplex
```

### Alpine Linux and direct packages

Prebuilt `.apk`, `.deb`, `.rpm`, and `.tar.gz` archives with `SHA256SUMS` are
also attached to every [GitHub Release](https://github.com/kitknox/rootplex/releases).
Linux packages install `/usr/bin/rootplex`, shell completions for bash, zsh, and
fish, and license notices.

### Shell completions and login service

```sh
rootplex completion zsh    # also supports bash, fish, powershell, nu
rootplex server install    # optional: run rootplex as a per-user launchd/systemd service
```

## Build from source

Use Go 1.27.5, a C toolchain with cgo enabled, Zig 0.17.1 and a Ghostty
checkout with the native snapshot C API. On macOS the C toolchain also
needs the system frameworks and Objective-C support from Xcode. On Linux
the PTY implementation uses libutil.

Set `GHOSTTY_SRC` to a trusted [Ghostty](https://github.com/ghostty-org/ghostty)
Git checkout containing the commit in [scripts/ghostty-revision](scripts/ghostty-revision).
The build exports that commit into the build directory, ignores local source edits
and compiles libghostty-vt in Zig's `ReleaseSafe` mode. By default, `make` uses
`.build/ghostty-src` if present and otherwise looks in `../ghostty`.

```sh
export GHOSTTY_SRC=/path/to/ghostty
make
./rootplex version
```

The build puts the static library and headers in `.build/ghostty` and writes
`./rootplex`. The first build may fetch Go and Zig packages. Fetch the pinned
commit if your checkout is shallow. To test another revision, set `GHOSTTY_REV`
to a full 40-character Git commit ID and run `make vt`. The revision must provide
`include/ghostty/vt/snapshot.h` and support the same native `GHOSTSNP` v1
snapshot format as your clients.

| Command | Output |
| --- | --- |
| `make` | Local server and CLI, also usable over SSH forwarding |
| `make TAGS=tailscale` | Adds the embedded node and host tailnet listeners |
| `make TAGS=tailcat` | Adds device pairing |
| `make full` | Builds Tailscale, Tailcat and tmux support into `.build/rootplex-full` |
| `make tmux` | Builds the optional tmux listener and control mode into `.build/rootplex-tmux` |
| `make TAGS="tailscale tailcat tmux"` | Builds all three options into `./rootplex` |
| `make source` | Packs the MIT-licensed source and tests in `.build/rootplex-source.tar.gz` |
| `make notices TAGS="tailscale tailcat"` | Collects Go, module and Ghostty licenses in `.build/THIRD_PARTY_NOTICES.txt` for that build |

The default server uses the Go standard library, x/sys, coder/websocket
and upstream GopherLua. Both optional network builds include go-qrcode.
See [go.mod](go.mod) for versions and [the dependency inventory](docs/dependencies.md)
for the wider set of modules considered.

## Start a session

```sh
./rootplex server start
./rootplex new work
./rootplex split -s work --split right
./rootplex send -s work 'pwd'
./rootplex send-key -s work enter
./rootplex capture -s work --trim
./rootplex ls --json
```

For an interactive terminal, run `./rootplex attach -t work`. Press **Ctrl-B**
then **%** to split, **?** for help or **d** to detach. Click a pane to
focus it or drag a divider to resize it. Use `./rootplex attach -r work`
to observe without taking ownership. See [terminal controls](docs/attach.md).

New panes include the server executable's directory in `PATH` and expose
it as `ROOTPLEX_BIN_DIR`. With the standard build, run `rootplex ls` from
any working directory inside a pane. For a renamed build, use its filename
instead, such as `rootplex-tmux ls`. Shell startup files can change `PATH`.
Reattaching leaves an existing shell's environment unchanged.

For a foreground server, use `./rootplex server run`. A command such as
`new` can also start the default local server automatically. Set
`--autostart=false` to require an existing server. Use `./rootplex help`
or `./rootplex help split` for more commands.

For scripts, use `rootplex events --all --json` for a stream of JSON events.
Plain `events` prints a readable summary. Use `--quiet` or `--json` separately.
Select one session for JSON window and block lists, for example
`rootplex window ls -s work --json`. A command usage error returns status 2
and a missing target returns 3. Commands that wait for a program can also
return the program's exit status.

For clients with a custom socket setting, on macOS
the default path is `~/Library/Application Support/rootplex/server.sock`.
On Linux it is `$XDG_STATE_HOME/rootplex/server.sock`, with the state home
defaulting to `~/.local/state`. Expand the home directory for clients that
require an absolute path. Automatic discovery in some clients expects a
specific executable name or socket location. For SSH, forward the socket or
configure its remote path directly.

## Connect Rex and Rootshell

On a Mac, run the following and choose **New Connection → Rex → This Mac**
in [rootshell](https://github.com/kitknox/rootshell#rex). The first command
starts the default rootplex server if needed.

```sh
rootplex server rex on
rootplex server rex status
```

Rex mode starts off. It shares your existing sessions on the owner-only Rex
socket. With a Tailscale-enabled build (`make TAGS=tailscale` or `make full`),
`server rex on` also listens on the Mac’s Tailscale IPs on port 7297.
In Rex on iPad or iPhone, choose **Add Host** and paste the URL printed by
`server rex status`. Tailscale encrypts the HTTP connection. Devices owned
by your Tailscale account get full shell access. See [host
Tailscale](docs/networking.md#host-tailscale) for the shared-device implications.

- `rootplex server rex on --local-only` keeps the socket and SSH access
  without starting a Rex network listener.
- `rootplex server rex off` stops both Rex listeners. Independently configured
  listeners, existing connections and sessions stay alive.
- Changes apply immediately and persist across starts. Earlier installations
  with Rex enabled stay local-only until you run `rootplex server rex on`
  with the updated server.

If Tailscale is unavailable, local access still works. The server retries
failed network setup every 30 seconds in Tailscale-enabled builds. Run
`rootplex server rex on` to retry immediately. A separate
`--extra-listen tailnet://:7297` uses the same port, so omit it when using
automatic Rex networking.

If Rex already owns the socket, Rootplex leaves it alone. Quit Rex when
safe and run `rootplex server rex on` again. If the socket is busy during
a later startup, Rootplex keeps serving its normal socket and reports
the saved mode as enabled but unavailable.

For SSH discovery, Rootshell also runs a command named `rex` on the host.
If the host has no Rex CLI, install Rootplex on the login shell's PATH
and create this wrapper once. It routes discovery through the Rex socket
so turning Rex mode off also stops discovery through the wrapper.

```sh
mkdir -p "$HOME/.local/bin"
( set -C
  printf '%s\n' '#!/bin/sh' 'exec rootplex -S rex "$@"' > "$HOME/.local/bin/rex"
) && chmod 700 "$HOME/.local/bin/rex"
```

## Connect tmux clients

Build with the `tmux` tag to accept the official tmux client and control
mode clients. The default build leaves out the protocol, commands, and
listener. To expose an existing local rootplex server, run the following
in a separate terminal and leave it running.

```sh
make tmux
.build/rootplex-tmux -S rootplex tmux serve --socket "$HOME/.rootplex/tmux.sock"
```

In another terminal, attach interactively or launch a control mode client.

```sh
tmux -N -S "$HOME/.rootplex/tmux.sock" attach -t work
tmux -N -S "$HOME/.rootplex/tmux.sock" -CC attach -t work
```

The minimum tested client is tmux 3.2a. The server advertises a 3.4
compatibility profile. See [tmux compatibility](docs/tmux.md) for the
integrated listener, direct control streams, proxying, and command limits.

## Select a server

```sh
./rootplex use rex        # Use the local rex socket across terminals
./rootplex use            # Show the effective server, source and address
./rootplex ls
./rootplex -S rootplex ls # Override the selection for one command
./rootplex use default    # Clear the saved choice
```

`rootplex use rootplex` explicitly saves the standard rootplex socket.
Both names select the `server.sock` under the corresponding local state
directory. They take precedence over saved host labels with the same name.
Selecting `rex` connects directly to its socket and never starts a server.

The CLI checks `-S` or `--server` first, then `ROOTPLEX_SERVER`, then the
saved preference, and finally the standard rootplex socket. A pane can
inherit `ROOTPLEX_SERVER`. In that case, `use` shows both the saved choice
and the active override. Use `-S` to override it for a single command.

All `use` operations work offline. The preference is stored in
`$XDG_CONFIG_HOME/rootplex/active-server`, normally
`~/.config/rootplex/active-server`. Client commands including `server status`
and `server stop` follow the selection. Local daemon commands such as
`server start`, `server run`, `server rex` and `server logs` ignore the saved preference.

For a separate instance, choose a private socket and pass its path on each
command with `-S` or export `ROOTPLEX_SERVER`.

```sh
export ROOTPLEX_SERVER="$HOME/.rootplex/dev.sock"
./rootplex server start
./rootplex new dev
./rootplex server status
./rootplex server logs -n 20
./rootplex server stop
```

**Treat a server connection as shell access.** The Unix socket defaults to
mode 0600. Plain TCP requires explicit anonymous access and gives any
reachable peer control of the account. Keep socket directories, state,
configuration and plugin executables private.

## State and configuration

Sessions hold windows, binary split trees, floating layers and detached
blocks. Multiple clients can view one session. The block owner controls the
terminal dimensions. Clients can transfer ownership and reconnect after
short interruptions. Moving a window or closing a pane for undo ends the
old streams. Open new streams for that window in its destination or after undo.

Use `server stop` for an orderly shutdown. With restoration enabled, the
server saves layout, working directories and native terminal snapshots.
Treat those files as sensitive. Restarting restores screen contents and
starts fresh shells unless an approved program can resume. Eight built-in
[program resume rules](docs/osc.md) accept authenticated reports by default.
Review them with `rootplex config check` and disable individual rules in
`init.lua`. Arbitrary previous commands are discarded.
Fresh processes return to the primary screen with terminal input modes
reset. If a saved block cannot start, the server logs the failure, drops
that block from the restored layout and continues recovering other panes.
Losing an extra listener leaves the main listener and sessions running.
The server accepts authenticated OSC 7577 reports and also supports
opt-in foreground detection for programs that do not report. A crash or
forced kill can lose changes since the last orderly shutdown.
`--restore=false` skips loading and saving session state and disables
program resume for that instance. Use
`--state-dir DIR` to choose a private state directory for an instance.
New directories use mode 0700. Rootplex leaves existing directory permissions
alone. In a shared base it keeps new state in a private `.rootplex-<uid>`
subdirectory. Existing flat state stays in place. State files must be regular
files owned by the server user, with one link and no group or other access.
Use a private parent directory too. Anyone with write access to the parent
may be able to rename or remove entries, including the embedded node directory.

Put Lua configuration in `~/.config/rootplex/init.lua` or use
`$XDG_CONFIG_HOME/rootplex/init.lua`, `ROOTPLEX_CONFIG` or `--config`.
Check it with `rootplex config check` and apply it with `rootplex config reload`.
Use trusted configuration files only. Both commands evaluate Lua, including
any top-level program launches.

- [OSC support and program resume](docs/osc.md)
- [Lua actions, keymaps and event handlers](docs/lua.md)
- [SSH, Tailscale, pairing, transfers and forwarding](docs/networking.md)
- [Local multi-account gateway](docs/login.md)
- [Executable block plugins](docs/plugins.md)

## Protocol

Revision 31 of the Rex-compatible WebSocket API has 83 control methods and
25 built-in block methods. Discovery reflects local-only permissions, enabled
creators and registered plugins. Optional transport operations require their
build tags.

```sh
./rootplex api list
./rootplex api describe session.bootstrap
./rootplex api call session.list '{}'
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

## Verification and scope

```sh
make test
make ci
make e2e
make smoke
```

`make ci` runs default tests, vet and race tests with all three options, and
`make vulncheck` for all options using the Go vulnerability database. The
scanner needs network access. The integration tests use temporary Unix sockets and PTYs. Run
`make e2e` to exercise the built executable through the CLI and wire
protocol, including restart, file copies, pane movement and reconnection.
Use `make e2e TAGS="tailscale tailcat tmux"` for all three options. On macOS,
`make smoke` compiles the Swift transport and snapshot decoder from the
[rootshell repository](https://github.com/kitknox/rootshell) in
`../rootshell` (or `ROOTSHELL_SRC`) against that checkout's standalone
GhosttyKit Mac Catalyst artifact. It opens a private server, bootstraps a
session, takes ownership, resizes a terminal, decodes the snapshot and checks
live keyboard input, output, keymaps, theme updates, splits and undo. It
does not render a GUI. The Go suite also exercises the terminal client in a
real PTY, including mouse input, resizing and detaching.

Validation targets macOS. The WebSocket tests cover API revision 31. See
[tested tmux clients](docs/tmux.md#versions-and-feature-selection) for tmux
coverage. Older API revisions, complete GUI behavior and every Lua extension
are unverified. The base server cross-compiles for Linux amd64 with musl.
Linux still needs native testing. The network tests use fixtures. Live enrollment, relay
pairing, privileged account switching, platform privacy grants and service
installation require separate environment testing. The account gateway is
local-only. Executable plugins use the rootplex JSON interface.

## License

[MIT](LICENSE) © 2026 Rootshell LLC. Dependencies retain their own licenses.
"Rex" is a name from Superlogical; rootshell, rootplex and Rootshell LLC are in
no way affiliated with Superlogical, Rex or tmux.
