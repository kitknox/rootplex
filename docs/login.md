# Local account gateway

A root administrator can use one private Unix socket to reach several local
accounts. The gateway checks the connecting process's Unix credentials and
accepts only UID 0. Each allowed account has its own server process, state and
terminal sessions. A connection grants shell and file access as that account.

## Account map

The default file is `/etc/rootplex/accounts.json`. Use strict JSON. Each key
under `accounts` is a client-facing alias. Its value is an existing local
username. The optional `default` chooses the alias for a client that sends no
selector. Without it, every connection must specify an alias.

```json
{
  "accounts": {
    "studio": "alice",
    "build": "builder"
  },
  "default": "studio"
}
```

Use names of 1 to 64 ASCII letters, digits, underscores, dots or hyphens.
The first character must be a letter, digit or underscore. The gateway rejects
unknown keys, duplicate keys, unresolved users, UID or group zero, and accounts
without an absolute home directory other than the filesystem root. An empty
`accounts` object with no default revokes every mapping.

## Operation

Run the installed executable as root in the foreground. The executable, map
and their parent directories must be root-owned with group and other write
bits clear. The runtime directory and its `accounts` subdirectory use mode
0700. Their sockets use mode 0600. Choose a runtime directory whose parent
already exists.

```sh
rootplex login-server --accounts /etc/rootplex/accounts.json --runtime-root /var/run/rootplex
```

The default endpoint is `/var/run/rootplex/login-server.sock`. Use `--listen`
to choose another filename directly inside the runtime directory. A root
client can select an alias on the command line.

```sh
rootplex -S /var/run/rootplex/login-server.sock --account build ls
```

The CLI also accepts an account as the username in the endpoint URL. It
offers the account selector alongside the control or data WebSocket
subprotocol. The gateway consumes that selector before routing the request.
Plain HTTP discovery requests use the default alias.

On first use the gateway opens a root-owned listener and launches the same
executable with the account's UID, GID, supplementary groups and a fresh
environment. It passes the listener as an inherited file descriptor. The
account process checks that each incoming connection is from UID 0. The
account's regular local socket under `~/.local/state/rootplex/` serves
commands launched inside its own terminals.

Send SIGHUP to the gateway after changing the map. A successful reload closes
connections for removed or changed aliases. A failed reload retains the
previous policy and logs an error. Stopping the gateway or removing an alias
leaves account servers and their sessions running. A subsequent gateway can
reuse a server with the same resolved identity and runtime directory.

## Scope and testing

This implementation supports macOS and Linux local Unix sockets. It does not
implement network login listeners, PAM, shadow account expiration checks,
HuJSON syntax, or per-caller remote authorization rules. Administrators must
maintain the explicit map when account access changes. No login service is
installed by this command.

`go test -race ./internal/login` exercises policy checks, the child launch
plan, connection routing and revocation with in-memory fixtures. It runs
without starting a privileged daemon or switching the test process's user.
