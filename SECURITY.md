# Security Policy

## Reporting a Vulnerability

Please **do not** report security vulnerabilities through public GitHub issues,
discussions, or pull requests.

Instead, use GitHub's Private Vulnerability Reporting form for this repository:

https://github.com/kitknox/rootplex/security/advisories/new

Include as much detail as possible to help reproduce and assess the issue:

- Affected `rootplex version` output, OS, and architecture
- Build tags enabled (e.g., default, `tailscale`, `tailcat`, `tmux`)
- Steps to reproduce or a minimal proof of concept
- Potential impact and any suggested mitigation

## Supported Versions

Security fixes are applied to the latest release on the `main` branch.

| Version | Supported |
| --- | --- |
| Latest release | Yes |
| Older releases | No |

## Security Model Notes

- Treat any connection to a `rootplex` server as shell access for the user
  running the server.
- Local Unix sockets default to mode `0600` inside private (`0700`) state
  directories.
- `rootplex config check` and `rootplex config reload` evaluate Lua
  configuration files; only use trusted configuration files.
- Session restoration snapshots contain terminal screen contents and should be
  treated as sensitive.
