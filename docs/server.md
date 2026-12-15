# Sessions and server management

## Start a session

```sh
rootplex server start
rootplex new work
rootplex split -s work --split right
rootplex send -s work 'pwd'
rootplex send-key -s work enter
rootplex capture -s work --trim
rootplex ls --json
```

For an interactive terminal, run `rootplex attach -t work`. Press **Ctrl-B**
then **%** to split, **?** for help or **d** to detach. Click a pane to
focus it or drag a divider to resize it. Use `rootplex attach -r work`
to observe without taking ownership. See [terminal controls](attach.md).

## Shell environment

New panes include the server executable's directory in `PATH` and expose
it as `ROOTPLEX_BIN_DIR`. With the standard build, run `rootplex ls` from
any working directory inside a pane. For a renamed build, use its filename
instead, such as `rootplex-tmux ls`. Shell startup files can change `PATH`.
Reattaching leaves an existing shell's environment unchanged.

### Terminal identity for new panes

Rootplex sets `TERM_PROGRAM=rootplex` by default. Some applications, including
versions of Codex that recognize Rex, use this name to decide whether to
subscribe to [live theme changes](protocol.md#terminal-theme-updates).

Run these commands on the server host as the account running rootplex.

```sh
rootplex terminfo program rex       # Advertise Rex to all programs in new panes
rootplex terminfo program           # Show the configured identity
rootplex terminfo status --json     # Inspect both term and term_program
rootplex terminfo program default   # Remove the preference and restore rootplex
```

You can also save `rootplex` explicitly with `rootplex terminfo program rootplex`.
The command works offline. The server reads
`$XDG_CONFIG_HOME/rootplex/term-program` (normally `~/.config/rootplex/term-program`)
each time it launches a pane. If you upgraded an older server, restart it once
to load the new binary. Later preference changes take effect without a restart.

Open a new pane and run `printenv TERM_PROGRAM` to verify the result. In an
existing shell, use `TERM_PROGRAM=rex codex` for one invocation. Changing the
identity leaves `TERM` and SSH configuration alone. The separate
[`rootplex use rex` command](#select-a-server) selects a server socket.

## Server startup

For a foreground server, use `rootplex server run`. A command such as
`new` can also start the default local server automatically. Set
`--autostart=false` to require an existing server. Use `rootplex help`
or `rootplex help split` for more commands.

## Scripting

Use `rootplex events --all --json` for a stream of JSON events.
Plain `events` prints a readable summary. Use `--quiet` or `--json` separately.
Select one session for JSON window and block lists, for example
`rootplex window ls -s work --json`. A command usage error returns status 2
and a missing target returns 3. Commands that wait for a program can also
return the program's exit status.

## Select a server

For [default socket paths and SSH forwarding](networking.md#unix-sockets-and-ssh),
expand the home directory if your client requires an absolute path.
Some clients look for a specific executable name or socket location.

```sh
rootplex use rex        # Use the local rex socket across terminals
rootplex use            # Show the effective server, source and address
rootplex ls
rootplex -S rootplex ls # Override the selection for one command
rootplex use default    # Clear the saved choice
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
rootplex server start
rootplex new dev
rootplex server status
rootplex server logs -n 20
rootplex server stop
```

**Treat a server connection as shell access.** The Unix socket defaults to
mode 0600. Plain TCP requires explicit anonymous access and gives any
reachable peer control of the account. Keep socket directories, state,
configuration and plugin executables private.

## Shared sessions

Sessions hold windows, binary split trees, floating layers and detached
blocks. Multiple clients can view one session. The block owner controls the
terminal dimensions. Clients can transfer ownership and reconnect after
short interruptions. Moving a window or closing a pane for undo ends the
old streams. Open new streams for that window in its destination or after undo.

## Shutdown and restoration

Use `rootplex server stop` for an orderly shutdown. It returns when the
server accepts the request, before saving and shutdown finish. For an
[upgrade](upgrade.md#idle-default-server), use `rootplex upgrade --restart-idle`
with the appropriate startup mode to wait for the replacement.

With restoration enabled, the
server saves layout, working directories and native terminal snapshots.
Treat those files as sensitive. Restarting restores screen contents and
starts fresh shells unless an approved program can resume. Eight built-in
[program resume rules](osc.md) accept authenticated reports by default.
Review them with `rootplex config check` and disable individual rules in
`init.lua`. Arbitrary previous commands are discarded.
Fresh processes return to the primary screen with terminal input modes
reset. If a saved block cannot start, the server logs the failure, drops
that block from the restored layout and continues recovering other panes.
Losing an extra listener leaves the main listener and sessions running.
The server accepts authenticated OSC 7577 reports and also supports
opt-in foreground detection for programs that do not report, including
[Antigravity CLI](osc.md#antigravity-cli). A crash or
forced kill can lose changes since the last orderly shutdown.

`--restore=false` skips loading and saving session state and disables
program resume for that instance.

## State directory

Use `--state-dir DIR` to choose a private state directory for an instance.
New directories use mode 0700. Rootplex leaves existing directory permissions
alone. In a shared base it keeps new state in a private `.rootplex-<uid>`
subdirectory. Existing flat state stays in place. State files must be regular
files owned by the server user, with one link and no group or other access.
Use a private parent directory too. Anyone with write access to the parent
may be able to rename or remove entries, including the embedded node directory.

## Lua configuration

Put [Lua configuration](lua.md) in `~/.config/rootplex/init.lua` or use
`$XDG_CONFIG_HOME/rootplex/init.lua`, `ROOTPLEX_CONFIG` or `--config`.
Check it with `rootplex config check` and apply it with `rootplex config reload`.
Use trusted configuration files only. Both commands evaluate Lua, including
any top-level program launches.
