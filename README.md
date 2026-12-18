# rootplex

rootplex is an open-source workspace server and terminal multiplexer written in
Go. Its tmux frontend and Rex-compatible WebSocket API share the same live
sessions.

Start a session in the CLI, split a pane in [rootshell](https://github.com/kitknox/rootshell)
and see the new layout in iTerm2. Detach from every client and your programs
keep running. You can even reconnect from an iPad using Rex over Tailscale.

## Why choose rootplex?

The **rootshell project** controls both the client and the rootplex server,
so it can add features that need changes on both ends. **Rex users** can
[keep the Rex app](docs/networking.md#rex-mode) and run a free, open-source
server they can inspect, build and modify under the [MIT license](LICENSE).

| If you use… | What rootplex adds to your workflow | When your current setup fits |
| --- | --- | --- |
| rootshell with [herdr control mode](https://github.com/kitknox/rootshell/blob/main/docs/herdr-control-mode.md) | Float a terminal over your splits and reconnect to the same workspace in Rex. rootshell restores native Ghostty snapshots directly. | You use herdr’s agent detection and workspace dashboard to manage Git worktrees. |
| rootshell with [herdr-core](https://github.com/kitknox/rootshell/blob/main/docs/herdr-core.md) | Arrange terminals into windows, splits and floating panes. Reconnect to the whole layout at once. | You want a list of persistent terminals you can open and detach individually. |
| rootshell with tmux control mode (`-CC`) | Restore Kitty images on reconnect and query program status directly. You can still attach [tmux and iTerm2](docs/tmux.md) to the same session. | You need full tmux compatibility. rootshell supports live graphics passthrough and, with tmux 3.8+, floating panes. |
| [Rex](https://www.superlogical.com/rex) with Superlogical’s server | Use an MIT-licensed server with a [tmux frontend](docs/tmux.md), [custom block plugins](docs/plugins.md) and [program restart rules](docs/osc.md#built-in-rules). | You prefer the bundled server and already have the automation you need with Rex actions and Lua. |

### What you can do in a rootplex session

- **See the current screen first.** When you reconnect, rootshell can display
  the screen and cursor from a [native Ghostty snapshot](docs/protocol.md)
  while scrollback and image data are still arriving. A long build log
  doesn't have to replay before you see the result.
- **Reconnect to graphics-heavy apps.** [terminal-browser](https://github.com/zenbu-labs/terminal-browser)
  draws web pages with Kitty graphics. In tmux control mode, rootshell can
  display live images through passthrough, but `capture-pane` can't recover
  their pixels. With a direct rootplex connection, the server tracks images
  and their positions in each pane. A snapshot can restore the page image
  without waiting for the browser to redraw it.
- **Run an [Xcode simulator](docs/simulator.md) in a pane.** On a Mac,
  run `rootplex sim on`, then `rootplex sim open "iPhone Duo"` to float a
  simulator beside your code in rootshell or Rex. Inspect accessibility elements,
  automate multi-touch gestures and record tests without bringing Xcode
  to the foreground.
- **Float a tool over your workspace.** Open a floating terminal over your
  editor in rootshell, minimize it, then dock it back into the layout.
  The [CLI viewer](docs/attach.md) supports floating panes but displays
  text and ANSI styling only.
- **Check which agent needs you.** For programs that report
  [OSC 7501 status](docs/osc.md#status-and-other-oscs), query a pane with
  `rootplex block call program_status -b BLOCK` to see progress, requests
  for input and results without parsing terminal output.
- **Automate a visible task.** Run `rootplex split --wait -- go test ./...`
  in a Go project to watch tests in a pane and return their exit status to
  your script. Follow events with `rootplex events --json`, capture output
  with `rootplex capture`, or write [Lua event handlers](docs/lua.md).
- **Give coding agents their own controls.** `rootplex skill setup` installs
  a guide for Antigravity CLI (`agy`), Claude Code, Codex, OpenCode or Pi.
  Agents can identify their own pane, start work in a neighboring split
  and read the result even if you switch windows. For Antigravity, run
  `rootplex skill setup --agent agy --hooks` to also load the guide at
  the start of each new conversation. See [setup and resume](docs/osc.md#antigravity-cli).
- **Resume supported programs after an orderly server restart.**
  [OSC 7577 restart rules](docs/osc.md#resume-a-program-after-a-server-restart)
  accept authenticated reports from eight tools. Claude Code needs the
  [SessionStart hook](docs/osc.md#claude-code). You can also opt in to
  [Antigravity CLI resume](docs/osc.md#antigravity-cli).

Start a new session on rootplex to try it. Existing sessions stay on their
original server.

## Architecture

```mermaid
flowchart TD
    local("Local rootshell and CLI") --> socket["Default Unix socket"]
    remote("Remote rootshell") --> https["Tailscale HTTPS"]
    rex("Rex") --> listeners["Optional Rex listeners"]
    tmux("tmux and iTerm2") --> frontend["Optional tmux frontend"]

    listeners --> api["rootplex server<br/>WebSocket API"]
    https --> api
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

## Install

**Already installed?** Run `rootplex upgrade` (v0.1.2+) to see upgrade
instructions and compare the CLI with your default local server. For earlier
versions, [choose your install method](docs/upgrade.md#upgrade-an-existing-installation). Save work before restarting the server. Updating the CLI
alone leaves an existing server on its previous version.

Prebuilt releases include the full feature set (local server, CLI, Tailscale,
Tailcat pairing, and tmux compatibility) for macOS (`arm64`, `amd64`) and Linux
(`amd64`, `arm64`). You can also [build from source](docs/build.md).

### Homebrew (macOS and Linux)

```sh
brew install kitknox/rootplex/rootplex
```

### Install script (macOS and Linux)

Follow the [installer instructions](docs/upgrade.md#install-script) to review
the script and select a version. The installer requires GnuPG and checks the
signed SHA-256 manifest before installing.

### Debian / Ubuntu (APT)

[Set up the signed APT repository](docs/upgrade.md#apt-setup-and-key-repair)
once, then run `sudo apt update && sudo apt install rootplex`. The same setup
repairs a missing key after a failed download.

### Fedora / RHEL / openSUSE (DNF / YUM)

[Configure the signed RPM repository](docs/upgrade.md#rpm-setup) before
installing with DNF or YUM.

### Alpine Linux and direct packages

[Check the download](docs/upgrade.md#direct-downloads-and-source-builds)
before using a release archive or standalone package. Linux packages install
`/usr/bin/rootplex`, shell completions for bash, zsh and fish, and license notices.

### Shell completions and login service

```sh
rootplex completion zsh    # also supports bash, fish, powershell, nu
rootplex server install    # optional: run rootplex as a per-user launchd/systemd service
```

## Start a session

Create a session named `work` and attach to it. The first command starts the
local server if needed.

```sh
rootplex new work
rootplex attach -t work
```

Press **Ctrl-B**, release it, then press **%** to split the pane, **?** for
help or **d** to detach. Run `rootplex attach -t work` again to reconnect.

Run `rootplex new` without a label for a random name like `bashful-clam`,
`recursive-radish` or `sudo-sandwich`.

Use `rootplex ls` to list sessions and `rootplex help` to explore commands.
See [terminal controls](docs/attach.md) for keyboard and mouse shortcuts.

## Connect Rex and rootshell

On the same Mac, choose **New Connection → rootplex & Rex → rootplex** in
rootshell. This uses the default rootplex socket. Rex mode is optional.

From another device on your tailnet, rootshell needs an **HTTPS** address
such as `https://studio.example.ts.net`. The HTTP listener on port 7297
doesn't support this connection. See [rootshell over Tailscale](docs/networking.md#rootshell-over-tailscale)
for setup, or [connect over SSH or use Rex mode](docs/networking.md#connect-rex-and-rootshell).

**A server connection grants shell access.** Only allow devices and users
you trust with your account.

### Live theme changes in Codex

For Codex versions that recognize Rex but skip live color updates in rootplex,
run this once on the server host as the account running rootplex.

```sh
rootplex terminfo program rex
```

New panes advertise `TERM_PROGRAM=rex` to all programs. This leaves `TERM`,
the server socket and existing shells unchanged. For an existing shell, run
`TERM_PROGRAM=rex codex`. If you upgraded a running server, restart it once
to load the new binary. Later changes apply to new panes without a restart.
Run `rootplex terminfo program` to check the preference or
`rootplex terminfo program default` to reset it. See
[terminal identity for new panes](docs/server.md#terminal-identity-for-new-panes)
for storage and verification details.

## Live Markdown in rootshell

With Remote Control enabled in rootshell, run these commands in the terminal
that owns the file. Use `-s SESSION`, `-b BLOCK` or `-C CLIENT` to select a
target when needed. Relative paths are expanded on the CLI host.

```sh
rootplex preview PLAN.md --split right
rootplex preview NOTES.md --float
rootplex preview list --json
rootplex preview focus --id ID
rootplex preview scroll --id ID --heading "Architecture"
rootplex preview scroll --id ID --line 42
rootplex preview highlight --id ID --lines 42-48
rootplex preview reload --id ID
```

The CLI calls the app's advertised `client.preview.*` actions through
`client.perform`. It prints a JSON result with a pane `id`. Reopening the same
file in that window focuses the existing preview. The host sends watch events
through the control connection. On systems using kqueue the server samples file metadata
every 250 ms to avoid opening every file in the containing directory.
Rendering, including Mermaid, happens in
rootshell. No web server is needed.

### Review from an agent

Have the reviewer enable **Share Review with Rootplex** on the document.
Target the same session. A private or closed review refuses access.

```sh
rootplex preview annotations --id ID --open --json
rootplex preview annotations --id ID --watch --json
rootplex preview comment --id ID --line 42 --text 'Should this be configurable?'
rootplex preview reply --id ID --comment COMMENT_ID --text 'Updated in this revision.'
rootplex preview resolve --id ID --comment COMMENT_ID
rootplex preview reopen --id ID --comment COMMENT_ID
rootplex preview close --id ID
```

The watch command checks once per second and outputs one JSON line per
changed snapshot. Without `--id`, it pins the pane from the first response.
Check the revision, source range, quote and outdated flag
before acting. Changes between polls may be combined. The app remains the
source of truth. Closing the pane or revoking access ends the watch.

## Connect tmux clients

With a prebuilt release, run this in a separate terminal and leave it running.

```sh
rootplex -S rootplex tmux serve --socket "$HOME/.rootplex/tmux.sock"
```

From another terminal, attach to the same `work` session.

```sh
tmux -N -S "$HOME/.rootplex/tmux.sock" attach -t work
```

For iTerm2, add `-CC` before `attach`. See [tmux compatibility](docs/tmux.md)
for control mode, supported commands and source build options.

## Documentation

- [Manage sessions, select a server and restore state](docs/server.md)
- [Connect over SSH or Tailscale, pair devices and transfer files](docs/networking.md)
- [Set up a local multi-account gateway](docs/login.md)
- [Configure Lua actions, keymaps and event handlers](docs/lua.md)
- [Track program status and configure restart rules](docs/osc.md)
- [Write executable block plugins](docs/plugins.md)
- [Explore the architecture and Rex-compatible WebSocket API](docs/protocol.md)
- [Build and test rootplex](docs/build.md) · [Contribute](CONTRIBUTING.md) · [Report a security issue](SECURITY.md)

## License

[MIT](LICENSE) © 2026 Rootshell LLC. Dependencies retain their own licenses.
"Rex" is a name from Superlogical; rootshell, rootplex and Rootshell LLC are in
no way affiliated with Superlogical, Rex or tmux.
