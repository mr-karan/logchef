# RFC 0001: Datasource Architecture for ClickHouse and VictoriaLogs

Status: Implemented (v2.0.0)
Date: 2026-04-08
Authors: Codex

This is the record of a shipped design. The code is the source of truth. The
full proposal is in Git history:
`git show 4b8c7a84:rfcs/0001-datasource-architecture-clickhouse-victorialogs.md`.

## Decisions

- SQL is not Logchef's internal query representation. Each backend keeps its
  native language, and every stored or sent query names its `query_language`.
- A source is a generic row with a `source_type`, provider-specific
  `connection_config` JSON and a unique `identity_key` that the provider
  computes.
- A backend is a provider behind `datasource.Provider`. `internal/core`,
  `internal/alerts` and the other callers reach a backend only through
  `datasource.Service`.
- RBAC, saved queries, alerts and the Explorer stay shared. A provider
  declares what it supports as capabilities, and the UI renders from them.

## Why

- **JSON config, not columns per backend.** Top-level columns would leak
  every backend's fields into the shared schema for good.
- **`identity_key`, not `UNIQUE(database, table_name)`.** Uniqueness rules
  differ per backend, so the provider owns them and SQLite and Postgres
  enforce one index.
- **`source_type` cannot change after creation.** Saved queries, alerts and
  the identity key all depend on it. To switch backends, create a new source.
- **The provider injects scope, tenant and auth.** Users never set tenant
  headers, datasource auth or the immutable source scope. That is what makes
  a source a meaningful RBAC unit on a shared VictoriaLogs cluster.
- **A blank credential on update keeps the stored one.** Responses redact
  credentials, so a client cannot send the old value back.

## Differs from the proposal

- LogchefQL was to stay ClickHouse-only. It compiles for every backend
  through the `LogchefQLCompiler` interface.
- VictoriaLogs condition alerts were deferred. They shipped.
- Standalone endpoints for source types, capabilities and `describe` were
  not built. Each source response carries `query_languages`, editor modes and
  `capabilities` (`ApplySourceMetadata`).
- A `row_locator` in every query response was not built. Log context is the
  optional `LogContextProvider` interface plus the `log_context` capability.
- Metadata moved behind one store contract with SQLite and Postgres adapters.

## Left out on purpose

- Creating VictoriaLogs storage objects from Logchef.
- Table stats for VictoriaLogs that match the ClickHouse page.
- Replacing `vmalert`. Logchef alerting stays its own workflow.
- A plugin model for third-party backends.

## Source of truth

- Provider interface, capabilities and the service: `internal/datasource/service.go`.
- ClickHouse provider: `internal/datasource/clickhouse_provider.go`.
  VictoriaLogs: `internal/victorialogs/`. Loki (RFC 0011): `internal/loki/`.
- Source model, identity keys and redaction: `pkg/models/source.go`.
- Store contract: `internal/store/store.go`. Both stores run
  `internal/store/storetest/`.
- Migrations: SQLite `000025` to `000027`, Postgres `000002`, with the
  upgrade from a pre-RFC database in `internal/store/sqlite/upgrade_test.go`.
- Provider conformance against live backends:
  `internal/datasource/providertest/providertest.go`.
- The seam is a lint rule: `datasource-seam` in `.golangci.yml`.
