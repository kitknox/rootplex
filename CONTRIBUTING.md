# Contributing to rootplex

Thank you for your interest in contributing to `rootplex`!

## Prerequisites

Building `rootplex` from source requires:

- **Go** (version specified in [go.mod](go.mod)) with cgo enabled and a C toolchain
  - macOS: Xcode / Command Line Tools (system frameworks and Objective-C support)
  - Linux: `gcc` or `clang` and `libutil` (part of glibc)
- **Zig** 0.17.1 (to build `libghostty-vt`)
- A local [Ghostty](https://github.com/ghostty-org/ghostty) Git checkout
  containing the commit pinned in [scripts/ghostty-revision](scripts/ghostty-revision)

## Building and Testing

Point `GHOSTTY_SRC` at your Ghostty checkout (or clone it into `.build/ghostty-src`):

```sh
export GHOSTTY_SRC=/path/to/ghostty
make
./rootplex version
```

Run tests and checks before opening a pull request:

```sh
make test
make vet
make race
make e2e
```

To test all optional build tags (`tailscale`, `tailcat`, `tmux`) plus
`govulncheck` (requires network access):

```sh
make ci
make e2e TAGS="tailscale tailcat tmux"
```

## Pull Request Guidelines

- Keep pull requests focused on a single bug fix or feature.
- Add or update unit/integration tests for behavioral changes.
- Run `gofmt` on modified Go files and verify `make vet` and `make test` pass.
- Update relevant documentation in `README.md` or `docs/` when changing CLI
  flags, configuration, or protocol behavior.
- Ensure all new code is compatible with the project's [MIT License](LICENSE).

## Reporting Security Issues

Please follow [SECURITY.md](SECURITY.md) rather than opening a public issue.
