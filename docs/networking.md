# Connecting to rootplex

A connection gives the client shell, file and forwarding access as the account
running the server. Keep the local Unix socket for administration. Add a
remote listener only for clients you trust with that account.

## Choose a connection

| Use case | Server option | Client endpoint | Build tag |
| --- | --- | --- | --- |
| Same account on the same host | Default | Local Unix socket | None |
| SSH with Unix socket forwarding | Default | Forwarded Unix socket | None |
| Independent Tailscale device | `--tailscale` | HTTPS URL in server status | `tailscale` |
| [rootshell via the host's Tailscale Serve](#rootshell-over-tailscale) | `--extra-listen tailnet-serve://:443` | HTTPS on the host's tailnet DNS name | `tailscale` |
| CLI over the host's Tailscale connection | `--extra-listen tailnet://:7297` | HTTP over the tailnet | `tailscale` |
| Device pairing in rootshell | `server pairing open` on the local socket | One-use pairing link | `tailcat` |

Prebuilt releases include both optional transports. If you
[build from source](build.md), use `make TAGS="tailscale tailcat"` for both.
The examples below assume `rootplex` is on your PATH. Each `server run`
example starts a foreground process. Choose one invocation per socket and
state directory.

### Unix sockets and SSH

The default socket is `~/Library/Application Support/rootplex/server.sock`
on macOS. On Linux it is `$XDG_STATE_HOME/rootplex/server.sock`, with
`~/.local/state` as the default state home. The default socket mode is
0600. A different path can be given as an absolute path or a Unix URL.
The default also checks the connecting process's user ID. If you grant
group access with `--socket-mode 0660`, every group member able to connect
gets full shell access and local administration, including pairing and
enrollment through the API. Check the socket's group. A macOS directory
can pass its `staff` group to sockets created under it. The CLI separately
checks for a same-user peer before sending an enrollment key.

On the server, choose a short socket path in a private directory.

```sh
rootplex server run --listen "$HOME/.rootplex/server.sock"
```

On the client, replace the destination and remote home path in this example.
The SSH process must stay connected. Use a unique local socket per server.

```sh
mkdir -p -m 700 "$HOME/.rootplex"
ssh -N -o ExitOnForwardFailure=yes \
  -L "$HOME/.rootplex/studio.sock:/home/alice/.rootplex/server.sock" alice@studio
```

In a second client terminal, select that socket with `-S` or set
`ROOTPLEX_SERVER`. In rootshell, configure the remote Unix socket path
in the SSH connection.

```sh
rootplex -S "$HOME/.rootplex/studio.sock" ls
```

The server sees the SSH account as a local peer. This also allows local-only
administration over that forward. See [Local account gateway](login.md)
for an administrator-managed, multi-account alternative.

**Plain TCP grants anonymous access.** The `http://` and `tcp://` server
listeners require `--allow-anonymous`. Every reachable caller can use the
server account, including other users of a shared loopback interface. These
listeners provide no TLS or application authentication. A WebSocket origin
allowlist only controls which browser origins may connect.

On plain HTTP, including `tailnet://`, the server checks a browser's
matching Host and Origin against the listener address and port, a configured
listener name, the host node's full tailnet DNS name, or `localhost` on
loopback. For a browser using an alias, a forwarded port or a separate web
app, explicitly allow its origin with an option such as
`--websocket-origin-pattern https://console.example.org`. Each allowed
origin can act with the connecting device's privileges. Native clients
without an Origin header can continue to use aliases and forwards.

## Connect Rex and rootshell

[rootshell](https://github.com/kitknox/rootshell#rex) can connect directly
to rootplex with Rex mode off.

- **On the same Mac**, choose **New Connection → rootplex & Rex → rootplex**
  to use the default rootplex socket. **This Mac** uses the separate Rex socket.
- **Over SSH**, put `rootplex` on the remote login shell's PATH and select
  **rootplex** under **Auto-start multiplexer** in the SSH connection.
- **From another device**, use [Tailscale HTTPS](#rootshell-over-tailscale)
  or a [one-use pairing link](#pair-a-device-with-rootshell).

### rootshell over Tailscale

If the host already runs Tailscale, use Tailscale Serve. Sign in to the same
Tailscale account on both devices. The tailnet needs MagicDNS and HTTPS
enabled, and the server account needs permission to manage Serve. Review
[which devices get shell access](#host-tailscale) before enabling the listener.

If the server is already running, `server start` won't add a listener to it.
Save your work before [stopping the server](server.md#shutdown-and-restoration)
with `rootplex -S rootplex server stop`. A restart can end running programs.

```sh
rootplex server start --extra-listen tailnet-serve://:443
rootplex -S rootplex server status
```

1. In `listeners`, find the entry for `tailnet-serve://:443` and read its
   `addresses`. For example, `studio.example.ts.net:443` gives you
   `https://studio.example.ts.net`. Keep the port if you chose one other than 443.
2. In rootshell, choose **New Connection → rootplex & Rex → Pair with a Server…**.
   Use **Paste** under **Link or Address**, or type the HTTPS URL and choose **Pair**.
   rootshell adds the WebSocket path automatically.

**Why doesn't port 7297 work?** Both `tailnet://:7297` and `server rex on`
serve HTTP over the encrypted tailnet. The rootshell address field accepts
HTTPS URLs and opens a secure WebSocket (`wss://`). Changing `http://` to
`https://` in the client cannot enable TLS on the server.

If you prefer a separate Tailscale identity, use [embedded Tailscale](#embedded-tailscale)
and paste its `tailscale.https.url` into the same field.

### Rex mode

Rex mode is off by default. To share sessions with clients that expect
the Rex socket, run `rootplex server rex on --local-only`. This starts the
default server if needed and adds the owner-only Rex socket.

To also allow the Rex app to connect over Tailscale, run the commands below.
**Devices owned by your Tailscale account get full shell access.** Review
the [shared-device implications](#host-tailscale) before enabling access.

```sh
rootplex server rex on
rootplex server rex status
```

With a prebuilt release or a build that includes the `tailscale` tag,
`server rex on` also listens on the Mac’s Tailscale IPs on port 7297.
In Rex on iPad or iPhone, choose **Add Host** and paste the URL printed by
`server rex status`. Tailscale encrypts the HTTP connection.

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

If Rex already owns the socket, rootplex leaves it alone. Quit Rex when
safe and repeat the enable command you chose. If the socket is busy during
a later startup, rootplex keeps serving its normal socket and reports
the saved mode as enabled but unavailable.

When **Rex** is selected for SSH discovery, rootshell runs `rex` on the host.
Skip this wrapper if you selected **rootplex**.
If the host has no Rex CLI, install Rootplex on the login shell's PATH
and create this wrapper once. It routes discovery through the Rex socket
so turning Rex mode off also stops discovery through the wrapper.

```sh
mkdir -p "$HOME/.local/bin"
( set -C
  printf '%s\n' '#!/bin/sh' 'exec rootplex -S rex "$@"' > "$HOME/.local/bin/rex"
) && chmod 700 "$HOME/.local/bin/rex"
```

## Embedded Tailscale

Run a separate Tailscale node inside the server process.

```sh
rootplex server run --tailscale --tailscale-hostname studio
```

Use a second terminal on the host to check the local socket. If the node
needs sign-in, request a login link and check status again.

```sh
rootplex server tailscale status
rootplex server tailscale login
rootplex server tailscale status
```

The status command prints the server status object. Open `tailscale.auth_url`
privately when present. A node in `needs_machine_approval` needs approval
from its tailnet administrator. After `tailscale.https.state` becomes
`available`, copy `tailscale.https.url` into rootshell's tailnet connection
or use that exact URL with the CLI.

```sh
rootplex -S https://studio.example.ts.net ls
```

MagicDNS and HTTPS certificates must be enabled for this listener. Failure
to start HTTPS disables the embedded node and sets `tailscale.error`.

- By default, both devices must be untagged and belong to the same Tailscale
  user. `--tailscale-allow-tailnet-members` accepts other identified nodes
  allowed by the tailnet policy. A tagged server needs this option. Use
  `--tailscale-advertise-tag tag:studio` for enrollment, repeating the flag
  for more tags.
- For unattended enrollment, `--tailscale-auth-key-file PATH` reads a key
  from a private file. `--tailscale-auth-key-file -` reads standard input
  in foreground mode. Keep the state directory private. It contains the
  enrolled device identity under `tsnet/`.
- `--tailscale-control-url` selects an HTTPS control server. Its DNS and
  certificate support must meet the same requirements.
- An already running server built with this tag can enable the node with
  `rootplex server tailscale enable --allow-tailnet-members=false`. Each
  enable call applies this access choice to new connections. Enrollment
  requires a Unix socket owned by a process running as your user and a
  direct Unix peer at the server. The CLI checks the selected connection
  before reading an enrollment key file. Network endpoints and account
  gateways cannot enroll. Use only trusted private socket forwards. Use
  `rootplex server tailscale rename --hostname=studio` to change the device
  name while it is running.
- `rootplex server tailscale disable` disconnects embedded clients and
  keeps enrollment. To remove enrollment, use `rootplex server tailscale logout`
  **while enabled**. The next server process must enable the node again,
  either with `--tailscale` or the local API.

## Host Tailscale

When the host already runs tailscaled, the local daemon supplies the node
identity and verifies each incoming peer. Use one of the following.

```sh
rootplex server run --extra-listen tailnet://:7297
rootplex server run --extra-listen tailnet-serve://:443
```

The first binds TCP on the host's assigned Tailscale addresses. A CLI client
on the tailnet uses an endpoint such as `http://100.80.0.2:7297`. The
tailnet carries the HTTP traffic. Use `rootplex server status` to see bound
addresses in `listeners`. Restart the listener if the host's IPs change.

The second requests a foreground HTTPS rule from Tailscale Serve. This
requires MagicDNS, HTTPS, permission to manage Serve, and support for a
Unix socket backend. The server refuses an occupied port and uses a private
socket for the proxy. The rule lasts for the daemon watch session. The
listener stops if the watch ends. It does not enable Funnel.

Both forms check the owner of the connecting **node**. Every user or process
that can connect through an admitted node shares its access. This includes
other accounts on the server host when the daemon identifies the connection
as its own node. `--tailnet-allow-identified` admits other identified nodes
permitted by the host's tailnet policy.

On a shared server, use the Unix socket for local clients and add
`--tailnet-deny-self` to reject connections from the host's own node.
It applies to both host listeners even with `--tailnet-allow-identified`.

```sh
rootplex server run --extra-listen tailnet://:7297 --tailnet-deny-self
```

These options leave embedded Tailscale unchanged. An embedded node has a
separate identity and can admit the host's Tailscale node as a peer. Treat
all users of every admitted device as trusted. `--tailscaled-socket PATH`
selects a daemon socket. Use a trusted LocalAPI endpoint.

## Pair a device with rootshell

A `tailcat` build can pair devices directly. No tailnet account is required.
Start the server with its local socket, then run the following there.

```sh
rootplex --timeout 35s server pairing open --name=Studio
rootplex server pairing status
```

Use `server pairing open --qr` in a build with pairing enabled to display a
scannable link. For a tailnet HTTPS address, use `server tailscale pair`.

1. Transfer the returned `link` privately to rootshell's pairing screen.
   It contains tunnel credentials and a one-use token. Keep it out of logs,
   screenshots and shared clipboard history.
2. Run `rootplex server pairing status` again. Compare the six digits at
   `pairing.request.code` with the digits on the device. The device supplies
   its own display name. Use the code to verify the device.
3. Set `device` below to the full `pairing.request.device_id`, including its
   prefix. Confirm only a match. Use `reject` instead of `confirm` for an
   unexpected request.

```sh
rootplex server pairing confirm --device-id="$device"
```

A link lasts five minutes, admits one device and is replaced by a later
`open`. `rootplex server pairing close` stops new pairings. To revoke a
paired device, take its `id` from `pairing.devices` and run
`rootplex server pairing remove --device-id="$device"`. Removal closes
existing connections. A build with pairing enabled starts the pairing
transport again when saved devices exist. Protect `pairing.json` in the
server state directory.

**Review the account after revocation.** A client with shell access can run
commands as the server user, including local-only administration through
the Unix socket. Removing a device closes its connections. Changes already
made through the account survive. Review `pairing.devices`, running sessions,
SSH authorized keys, login items, scheduled jobs and shell startup files.
Replace any credentials the device may have obtained. Keep old links
private too. Only the one-use token expires with the pairing window.

New pairings use Tailscale DERP node `derp1f.tailscale.com` (pairing ID
1001) without fetching a relay directory. Existing pairings keep their
saved host. Set `ROOTPLEX_RELAY_LIST` to explicitly select the first active
entry of a custom directory during initial setup. Use a trusted HTTPS
directory. The client must resolve
the same numeric relay ID to that host. The server currently uses one relay
without automatic failover. A local status of `on` means the tunnel listener
started. Check actual connectivity from the device. The rootplex CLI
administers pairing locally and does not dial a pairing link.

## Named hosts and file copies

Store a convenient label on the local server. Use the actual URL supplied
by your server. The session `work` in the examples is on the remote host.
Saved addresses without a scheme use HTTPS, including `host:port` and
`[IPv6]:port`. Give an explicit `http://` URL for a plaintext listener.
Absolute Unix socket paths continue to select a local socket.
The saved host ID helps detect an unexpected server response, but the
server supplies that ID itself. Authorized clients can edit the saved hosts.
Use a trusted connection such as verified HTTPS or SSH for authentication.

```sh
rootplex hosts add studio https://studio.example.ts.net
rootplex hosts check studio
rootplex -S studio new work
rootplex -S studio cp -s work notes.txt :notes.txt
rootplex cp -s work -r studio:project ./project-copy
rootplex -S studio cp -s work --progress ':reports/*.csv' ./reports/
```

The server side uses a leading colon or a host label followed by a colon.
Paths there start in the server account's home directory unless absolute.
Quote patterns for remote expansion. Local paths are literal after shell
expansion, so enclosing `'report[2].txt'` in quotes uploads that exact file.
Use `-r` for directories. A destination
ending in a slash must already be a directory. Each copy uses a temporary
filesystem block in an existing session.

Copies stream an archive to a private staging folder, verify entry and byte
counts, and check file versus directory conflicts before merging. The
downloader checks all top-level names against the requested filenames or
patterns and only accepts directories with `-r`. A wildcard authorizes
any matching basename. To copy a remote `.`, `..` or `~`, specify a new
destination name, for example `rootplex cp -s work -r studio:. ./home-copy`.
Existing directories retain unrelated files. A file can replace another file. An
I/O failure during a multi-file merge can leave some completed changes.
The sender follows source symlinks at the top level. The downloader
rejects top-level symlink entries and preserves nested symlinks.

`--no-fs` disables filesystem blocks and these tree copies. Terminal file
uploads, downloads, directory listings and shell access remain available.
Dropping files on a terminal uploads them into private temporary directories
and pastes the quoted paths in the original order. It does not submit the
command. Uploaded files remain on the server after the paste.

## TCP, Unix socket and agent forwarding

Forwards run in the foreground. Use separate terminals for the examples.
The client and server each resolve their own target paths and hostnames.

```sh
rootplex -S studio forward new -s work -L 8080:127.0.0.1:3000
rootplex -S studio forward new -s work -R 9000:127.0.0.1:8000
rootplex -S studio forward new -s work -L "$HOME/.rootplex/app.sock:/run/app.sock"
rootplex -S studio forward open -s work --url-only http://localhost:3000/preview
rootplex -S studio forward share -s work 8000
rootplex -S studio forward ls -s work
```

`-L` listens on the client and connects from the server. `-R` reverses
those roles. TCP listeners use loopback unless a bind address is given.
A listen port of zero chooses a free port. `open` prints a local URL and
normally opens it. `share` prints the remote listener. The underlying
service may still require a particular HTTP Host header or TLS name.

`rootplex -S studio forward ssh-agent -s work` uses the client's
`SSH_AUTH_SOCK` or an explicit `--agent PATH`. Programs running as the
server account can request signatures while it is active. Only forward
an agent to a trusted account. A shell startup file that replaces
`SSH_AUTH_SOCK` overrides the session's agent routing.

Use Ctrl-C to stop a foreground forward. To stop a specific one from another
terminal, use `rootplex -S studio forward close -s work "$id"` with its ID
from `forward ls`. An abruptly killed client can leave an orphaned block.
Repeating the same forward on the same host and account can reclaim its
released block. This requires a matching forward label and fixed endpoints.
For dynamic reverse ports and forwards created without a matching label,
close the orphan explicitly.
Inspect the list before using `forward close --orphaned` in that session.
