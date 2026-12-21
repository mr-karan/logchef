# Contributing to Logchef

Contributions are welcome. By contributing, you agree that your work is
licensed under the AGPLv3.

## Set up

Follow the [Development Setup Guide](https://logchef.app/contributing/setup),
or use the Nix shell, which carries Go, Bun, the Rust toolchain and the sqlc
and golangci-lint versions that CI pins:

```bash
nix develop          # or `direnv allow`
nix flake check      # builds the packages, runs the NixOS VM test, and fails
                     # if the shell's sqlc or golangci-lint drift from CI
```

A change to `frontend/bun.lock`, `frontend/package.json`, `go.mod` or `go.sum`
makes the fixed-output hashes in `nix/logchef.nix` stale. Run
`just nix-hashes`, which computes every system's hashes on one machine, and
commit the result; the Nix workflow fails until you do.

[dev/README.md](./dev/README.md) starts the local stack. Docker runs the
ClickHouse, VictoriaLogs, Loki and Dex services.

## Before you open a pull request

- Run the checks for what you changed. [AGENTS.md](./AGENTS.md) lists them
  with the repository rules, and CI runs the same ones.
- Add tests for new behavior.
- Update the docs under `docs/` when a feature changes, and add a
  `CHANGELOG.md` entry.

## Pull requests

- One change per pull request, with a title in the form the Git log uses:
  `feat(scope): ...`, `fix(scope): ...`, `docs: ...`, `refactor: ...`.
- Say what changed, why, and how you tested it. Add screenshots for a UI
  change and mark a breaking change.
- Pull requests merge by rebase.

## Help

- Bugs and feature requests: GitHub issues.
- Questions and ideas: GitHub Discussions.
- Documentation and roadmap: https://logchef.app and
  https://logchef.app/contributing/roadmap
