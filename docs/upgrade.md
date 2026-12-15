# Upgrade Rootplex safely

Use the same installation method on each host. Rootplex does not update
itself. Follow [stable releases](https://github.com/kitknox/rootplex/releases/latest)
for fixes and review the [support policy](../SECURITY.md#supported-versions).

Starting with v0.1.2, run `rootplex upgrade` to see the executable path,
installation advice and default local server version. This command checks
local package ownership. It does not check GitHub for newer releases, run
a package manager or stop the server. It ignores saved server preferences
and `ROOTPLEX_SERVER`. On older versions, use the table below directly.

## Before you upgrade

Run these from a separate terminal **outside Rootplex** on the server host,
as the user who runs the server. Keep a separate SSH connection open if remote.

```sh
command -v rootplex
rootplex version
rootplex use
rootplex -S rootplex --autostart=false api call server.version '{}'
```

The last command checks the default local server without starting it.
Compare its `rex_version` with the CLI version. If you use a custom socket,
substitute its path for `-S rootplex` throughout. Check the target before
stopping anything. A saved selection can point at Rex or another host.

**Save work and finish running jobs first.** A restart disconnects clients
and ends pane processes. With [restoration](server.md#shutdown-and-restoration)
enabled, an orderly shutdown saves layout and screen contents. Shells start
fresh and only [eligible programs](osc.md) can resume. Detaching alone
doesn't protect a running job.

## Upgrade an existing installation

Choose one row. If the package manager cannot find Rootplex, check the
original install method before installing another copy on your PATH.

| Installed with | Upgrade command |
| --- | --- |
| Homebrew | `brew update && brew upgrade kitknox/rootplex/rootplex` |
| APT repository | `sudo apt update && sudo apt install --only-upgrade rootplex` |
| DNF repository | `sudo dnf --refresh upgrade rootplex` |
| YUM repository | `sudo yum update rootplex` |
| Install script | [Rerun the installer in the original directory](#install-script) |
| Standalone package, archive or source | [Verify and replace the existing installation](#direct-downloads-and-source-builds) |

Stop on any signature, checksum or repository refresh error. Once the
upgrade succeeds, [restart and verify](#restart-and-verify).

## Restart and verify

Run `rootplex version` first. If it still shows the old version, check
`type -a rootplex` for another installation. If no server was running,
start it as usual when needed.

Run `rootplex upgrade` again. Plain `rootplex server status` also warns
on stderr when the selected server is older than the CLI. JSON output
is unchanged.

### Idle default server

If the default local server is older and has no sessions or other clients,
choose **one** command. The first starts a new background process with
default settings. The second relies on your existing login service to
start the replacement. Both verify the new version.

```sh
rootplex upgrade --restart-idle manual    # standard background server only
rootplex upgrade --restart-idle service   # launchd or systemd login service only
```

For a slow login service, put `--timeout 30s` before `upgrade`. If verification
times out, check the server version and logs before trying again. If the
server is busy, wait until jobs finish or plan an interruption as below.

### Active sessions or custom startup options

Use this procedure when you need to reuse custom flags, or when you
accept that running processes will end. Save work first. The stop command
returns when the request is accepted. Shutdown and saving can still be
in progress.

```sh
rootplex -S rootplex --autostart=false server stop
```

- **Manual start** — Wait for shutdown, then run `rootplex server start`.
  Reuse any custom socket, state directory, config and listener flags.
  For a foreground server, rerun the original `rootplex server run` command.
- **Login service** — The generated launchd or systemd service restarts
  automatically. Give it a few seconds. If its executable path changed
  (for example, a versioned Homebrew path), preview `rootplex server install --dry-run`
  and rerun `rootplex server install` with the original service flags
  after `--`. Changing the definition can restart the service.

```sh
rootplex version
rootplex -S rootplex --autostart=false api call server.version '{}'
rootplex -S rootplex --autostart=false ls
```

Check that `rex_version` matches the new release before reattaching.
If the server is unavailable, check `rootplex server logs` and the service
path. Preserve your private state directory while troubleshooting.

## APT setup and key repair

Use this for initial setup or `NO_PUBKEY 7E4BA674B8942CDB`. A failed first
download can leave a missing or empty keyring. That ID belongs to a signing
subkey. Confirm the **primary fingerprint** below against a trusted copy
of this guide before installing the key. The same key signs RPM metadata.

```text
4C02 757C 260A 0E06 B5FE  5FB1 CE66 2E91 0DA1 4F59
```

With curl and GnuPG installed, run the whole block. It checks the download
before replacing the key and limits trust to the Rootplex APT source.
If you created a separate Rootplex source file, avoid duplicate entries.

```sh
(
  set -eu
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  curl -fsSL --proto '=https' --proto-redir '=https' https://kitknox.github.io/rootplex/gpg.key -o "$tmp/key.asc"
  gpg --batch --show-keys --with-colons "$tmp/key.asc" > "$tmp/info"
  fingerprint=$(awk -F: '$1=="pub"{primary=1} $1=="fpr" && primary{print $10; primary=0}' "$tmp/info")
  if [ "$fingerprint" != 4C02757C260A0E06B5FE5FB1CE662E910DA14F59 ]; then
    echo "Unexpected Rootplex signing key" >&2
    exit 1
  fi
  gpg --batch --dearmor -o "$tmp/rootplex.gpg" "$tmp/key.asc"
  sudo install -D -m 0644 "$tmp/rootplex.gpg" /usr/share/keyrings/rootplex.gpg
  echo 'deb [signed-by=/usr/share/keyrings/rootplex.gpg] https://kitknox.github.io/rootplex/apt stable main' |
    sudo tee /etc/apt/sources.list.d/rootplex.list
  sudo apt update
)
```

Check that the Rootplex index refreshed successfully, then run
`apt policy rootplex` and `sudo apt install rootplex`. Never bypass
[APT authentication](https://manpages.debian.org/stable/apt/apt-secure.8.en.html).

## RPM setup

On systems using DNF or YUM, save the following as
`/etc/yum.repos.d/rootplex.repo` with `sudoedit`. Keep `$basearch` literal.

```ini
[rootplex]
name=rootplex
baseurl=https://kitknox.github.io/rootplex/rpm/$basearch
enabled=1
gpgcheck=1
repo_gpgcheck=1
gpgkey=https://kitknox.github.io/rootplex/gpg.key
```

Run `sudo dnf install rootplex` or `sudo yum install rootplex`.
Compare each key prompt with the [full fingerprint above](#apt-setup-and-key-repair).
Decline an unexpected key. [DNF](https://dnf.readthedocs.io/en/latest/conf_ref.html#repo-gpgcheck)
can ask separately for metadata and package verification.

## Install script

Install GnuPG (including `gpgv`) first. The v0.1.2 installer requires a
signed manifest. For releases before v0.1.2 there is no signature. If a new
release is still being signed, wait for `SHA256SUMS.asc` and retry.

Download the script from a chosen release into a new private directory.
Replace `v0.1.2` with the desired stable tag. Inspect it before running it.

```sh
work=$(mktemp -d) &&
  curl -fsSL --proto '=https' --proto-redir '=https' https://raw.githubusercontent.com/kitknox/rootplex/v0.1.2/scripts/install.sh -o "$work/install.sh" &&
  less "$work/install.sh"
```

If you trust the script, run it as your user. Match the original directory
and tag. Omit `--version v0.1.2` to fetch the latest stable archive.

```sh
sh "$work/install.sh" --version v0.1.2 --dir "$HOME/.local/bin"
```

The installer verifies `SHA256SUMS.asc` with the pinned Rootplex key, then
checks the archive against `SHA256SUMS` before replacing the binary. Don't overwrite a package manager's copy.

## Direct downloads and source builds

In a new directory, download your file, `SHA256SUMS` and `SHA256SUMS.asc`
from the [same stable release](https://github.com/kitknox/rootplex/releases).
Verify the manifest first. This example uses the primary fingerprint from
[APT setup](#apt-setup-and-key-repair) and an isolated keyring.

```sh
(
  set -eu
  GNUPGHOME=$(mktemp -d)
  export GNUPGHOME
  trap 'rm -rf "$GNUPGHOME"' EXIT
  curl -fsS https://kitknox.github.io/rootplex/gpg.key -o "$GNUPGHOME/key.asc"
  gpg --no-options --batch --no-autostart --import "$GNUPGHOME/key.asc"
  gpg --no-options --batch --export 4C02757C260A0E06B5FE5FB1CE662E910DA14F59 > "$GNUPGHOME/rootplex.gpg"
  gpgv --keyring "$GNUPGHOME/rootplex.gpg" SHA256SUMS.asc SHA256SUMS
)
```

Only after a good signature, select the exact filename you downloaded.
For example, on Linux amd64 run

```sh
awk '$2=="rootplex_0.1.2_linux_amd64.deb"' SHA256SUMS | sha256sum -c -
```

On macOS use `shasum -a 256 -c -`. Proceed only if your file reports
`OK`. The signed manifest covers the release archives and standalone
packages. Package managers can also require native package signatures.
Keep those checks enabled.

For a verified DEB, use `sudo apt install ./rootplex_0.1.2_linux_amd64.deb`.
For a standalone RPM, configure the [signed repository](#rpm-setup) and
use the DNF upgrade command above. For Alpine, there is no signed Rootplex
APK feed. The release APK has a signed checksum but no native APK signature.
Build from a trusted checkout if your package manager rejects it.

For a tarball, extract into a private directory. Stage the new executable
beside the existing one and rename it into place. For example, from the
extracted folder for a user-local install run

```sh
(
  set -eu
  dest="$HOME/.local/bin"
  staged=$(mktemp "$dest/.rootplex.XXXXXXXX")
  install -m 0755 ./rootplex "$staged"
  mv -f "$staged" "$dest/rootplex"
)
```

For source builds, check out the desired release tag
from the official repository, [rebuild with the same features](build.md)
and replace your previous binary. Then [restart and verify](#restart-and-verify).
