# Contributing to rootplex

Thank you for your interest in contributing to `rootplex`!

## Building and testing

Follow [Build from source](docs/build.md) for prerequisites, the pinned
Ghostty checkout and build options. Before opening a pull request, run
the [standard checks](docs/build.md#verification).

## Pull Request Guidelines

- Keep pull requests focused on a single bug fix or feature.
- Add or update unit/integration tests for behavioral changes.
- Run `gofmt` on modified Go files and verify `make vet` and `make test` pass.
- Update relevant documentation in `README.md` or `docs/` when changing CLI
  flags, configuration, or protocol behavior.
- Ensure all new code is compatible with the project's [MIT License](LICENSE).

## Reporting Security Issues

Please follow [SECURITY.md](SECURITY.md) rather than opening a public issue.
