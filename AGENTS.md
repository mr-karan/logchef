# AGENTS.md

Logchef is a log analytics platform: a Go (Fiber) backend, a Vue 3 frontend
and a Rust CLI. Metadata lives in SQLite or Postgres. Logs live in
ClickHouse, VictoriaLogs or Grafana Loki.

## Checks

Run the check for what you touched before you commit. CI runs the same ones,
and their failures say what to fix.

- Go: `just check` (fmt, vet, lint, sqlc, tests). It regenerates the sqlc
  code, so commit that diff with your query change.
- Frontend, in `frontend/`: `bun run typecheck` and `bun run test`.
- CLI: `just check-cli`.

`just --list` shows every recipe. `dev/README.md` sets up the local stack.

## Rules that no check holds

- A metadata change goes to both stores, `internal/store/sqlite` and
  `internal/store/postgres`: a migration pair, `queries.sql`, then
  `just sqlc-generate`, and a case in `internal/store/storetest/`, which runs
  against each store.
- Treat migrations as forward-only. The down files are thin, and a bad
  migration on a live database means restoring a backup.
- A LogchefQL change covers the grammar and all three generators in
  `internal/logchefql/`, and the editor support in
  `frontend/src/utils/logchefql/`.
- This is a public repository. Commit no credentials, internal URLs or
  organization-specific configuration.
- Merge a PR with rebase, never a merge commit: `gh pr merge <n> --rebase`.
  For a stack, merge the bottom PR, move the next branch onto main without
  the merged commits
  (`git rebase --onto origin/main <old-parent-tip> <branch>`), push it with
  `--force-with-lease`, retarget its PR to `main`, and merge it the same way.
- `rfcs/` holds the full text of a proposal and a short record of a shipped
  one. When a feature ships, cut its RFC to the record (decisions, why, left
  out, not built, pointers to code and tests) and set `Status: Implemented`.
