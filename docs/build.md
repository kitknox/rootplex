# Build rootplex from source

## Prerequisites

- Go 1.27.5 (see [go.mod](../go.mod)) with cgo enabled
- A C toolchain with the Xcode system frameworks and Objective-C support
  on macOS, or GCC or Clang with libutil on Linux
- Zig 0.17.1, Git and Make

## Build the server and CLI

From the rootplex repository, fetch the [pinned Ghostty commit](../scripts/ghostty-revision)
for libghostty-vt. Skip this step if you already have a trusted
[Ghostty](https://github.com/ghostty-org/ghostty) checkout containing that commit.

```sh
git init -q .build/ghostty-src
git -C .build/ghostty-src fetch --depth 1 https://github.com/ghostty-org/ghostty.git "$(cat scripts/ghostty-revision)"
```

By default, `make` looks in `.build/ghostty-src` and then `../ghostty`.
To use a different checkout, run `export GHOSTTY_SRC=/path/to/ghostty` first.

```sh
make
./rootplex version
```

To follow the [quick start](../README.md#start-a-session) from this directory,
use `./rootplex` in place of `rootplex`. The default build supports local
sessions and SSH. For the same features as a prebuilt release, run
`make TAGS="tailscale tailcat tmux"`.

## Ghostty revisions

The build exports the selected commit into the build directory, ignores local
source edits and compiles libghostty-vt in Zig's `ReleaseSafe` mode.

The static library and headers go in `.build/ghostty`. The first build may
fetch Go and Zig packages. If a shallow checkout lacks the pinned commit,
fetch it before building.

To test another revision, set `GHOSTTY_REV`
to a full 40-character Git commit ID and run `make vt`. The revision must provide
`include/ghostty/vt/snapshot.h` and support the same native `GHOSTSNP` v1
snapshot format as your clients.

## Build options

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
See [go.mod](../go.mod) for versions and [the dependency inventory](dependencies.md)
for the wider set of modules considered.

## Verification

Run the standard checks before opening a pull request.

```sh
make test
make vet
make race
make e2e
```

The integration tests use temporary Unix sockets and PTYs. `make e2e`
exercises the built executable through the CLI and wire protocol, including
restart, file copies, pane movement and reconnection.

To check all three optional features, run these additional commands.

```sh
make ci
make e2e TAGS="tailscale tailcat tmux"
```

`make ci` runs the default tests, then vet and race tests with all three
options. It also runs `make vulncheck` for all options using the Go
vulnerability database. The scanner needs network access.

### rootshell smoke test (macOS)

On macOS, `make smoke` compiles the Swift transport and snapshot decoder from the
[rootshell repository](https://github.com/kitknox/rootshell) in
`../rootshell` (or `ROOTSHELL_SRC`) against that checkout's standalone
GhosttyKit Mac Catalyst artifact. It opens a private server, bootstraps a
session, takes ownership, resizes a terminal, decodes the snapshot and checks
live keyboard input, output, keymaps, theme updates, splits and undo. It
does not render a GUI. The Go suite also exercises the terminal client in a
real PTY, including mouse input, resizing and detaching.

## Test coverage

[CI](../.github/workflows/ci.yml) runs only when manually triggered in GitHub
Actions. It tests macOS and Linux. The WebSocket
tests cover negotiation through API revision 57. The Swift smoke test runs at 31 and 57. See
[tested tmux clients](tmux.md#versions-and-feature-selection) for tmux
coverage. Older API revisions, complete GUI behavior and every Lua extension
are unverified. The base server cross-compiles for Linux amd64 with musl.
The network tests use fixtures. Live enrollment, relay
pairing, privileged account switching, platform privacy grants and service
installation require separate environment testing. The account gateway is
local-only. Executable plugins use the rootplex JSON interface.


## Stable release builds

The CI and cross-platform Release workflows are manual. Pushing a tag
does not start a second build. On macOS, run the full tests, then use
`./scripts/release-local.sh 0.1.2` with the new version number. Review
the files under `.build/release-0.1.2/dist`. Publish from a clean commit
already on GitHub with `./scripts/release-local.sh 0.1.2 --publish`.
This rebuilds the packages and updates the Homebrew tap.

Publishing a stable GitHub release triggers the Linux repository workflow.
It downloads the ten packages, recomputes their hashes, signs the matching
manifest with the release key and uploads `SHA256SUMS.asc`. It also updates
the signed APT and RPM repositories. Wait for that workflow and Pages
deployment, then [verify the signature](upgrade.md#direct-downloads-and-source-builds)
and check both package repositories. If signing fails, fix the cause and
rerun the workflow for the same tag without replacing the packages.
