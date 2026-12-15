# rootplex

rootplex is an open-source workspace server and terminal multiplexer written in
Go. Its tmux frontend and Rex-compatible WebSocket API share the same live
sessions.

Start a session in the CLI, split a pane in [rootshell](https://github.com/kitknox/rootshell)
and see the new layout in iTerm2. Detach from every client and your programs
keep running. You can even reconnect from an iPad using Rex over Tailscale.

- **[Live program status (OSC 7501)](docs/osc.md#status-and-other-oscs)** lets
  clients track progress in each pane and see when a task finishes or fails.
- **[Program restart (OSC 7577)](docs/osc.md#resume-a-program-after-a-server-restart)**
  lets rootplex relaunch supported programs in their panes and resume their
  sessions after an orderly server restart. Built-in rules accept
  authenticated reports from eight tools. Claude Code needs the
  [SessionStart hook](docs/osc.md#claude-code). You can also opt in to
  [Antigravity CLI resume](docs/osc.md#antigravity-cli).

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

Prebuilt releases include the full feature set (local server, CLI, Tailscale,
Tailcat pairing, and tmux compatibility) for macOS (`arm64`, `amd64`) and Linux
(`amd64`, `arm64`). You can also [build from source](docs/build.md).

### Homebrew (macOS and Linux)

```sh
brew install kitknox/rootplex/rootplex
```

### Install script (macOS and Linux)

The [install script](scripts/install.sh) downloads the latest release,
verifies its SHA-256 checksum against `SHA256SUMS` and installs `rootplex` in
`/usr/local/bin`. If that directory isn't writable, it uses `~/.local/bin`.

```sh
curl -fsSL https://raw.githubusercontent.com/kitknox/rootplex/main/scripts/install.sh | sh
```

Use `--version` to pin a release and `--dir` to choose the install directory.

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

## Start a session

Create a session named `work` and attach to it. The first command starts the
local server if needed.

```sh
rootplex new work
rootplex attach -t work
```

Press **Ctrl-B**, release it, then press **%** to split the pane, **?** for
help or **d** to detach. Run `rootplex attach -t work` again to reconnect.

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
