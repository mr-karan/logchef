# RFC 0010: ClickHouse schema advisor

Status: Implemented (v2.8.0)
Date: 2026-11-15
Authors: Karan Sharma

This is the record of a shipped design. The code is the source of truth. The
full proposal is in Git history:
`git show 01fe112d:rfcs/0010-clickhouse-schema-advisor.md`. Code comments that
cite a section, a rule (R1 to R8) or a unit (U13) of this RFC refer to that
text.

## Decisions

- Logchef joins what it already holds: the filters users run against a
  source, and the metadata of the table behind it. A report lists findings,
  each with evidence, expected gain, cost and, where an in-place `ALTER`
  applies, the DDL to copy.
- Logchef never runs the DDL.
- The one new write path is a daily rollup of each query's filter shape:
  columns, paths and match kinds, never values, query text or a user id.
- Analysis runs on demand or on a weekly job per source, reads system tables
  plus one budgeted sample, and stores the latest report per source.
- A fixed rule set with constant thresholds. A rule ships only when its build
  gate passes: an integration test that executes the generated DDL on a table
  with existing parts.
- Usage comes from the source. Metadata and DDL refer to the table that owns
  the data, when the source is a view or a `Distributed` table.
- Reading, refreshing and dismissing need a global admin.

## Why

- **Never run `ALTER`.** The connection's permissions are the security
  boundary, and RFC 0002 recommends a read-only user. Running DDL would need
  a privileged connection per source.
- **A rollup, not query history.** History keeps 200 rows per user across all
  sources, and demo mode records nothing.
- **A rollup per shape, not per column.** The sort key rule needs to know
  which columns occur together.
- **Not `system.query_log` as the base.** Many deployments deny it, it is
  local to one server, and arbitrary SQL is harder to analyze than LogchefQL.
  It is read only as an evidence line on each finding.
- **Thresholds are constants, not configuration.**
- **Admins only.** Table sizes, index names and other teams' usage are admin
  data. Team admins would see other teams' usage.
- **Sort key and partition findings state the proposed key and no migration
  recipe.** A safe cutover depends on ingestion, replication and dependent
  views that Logchef cannot see. For the same reason the retention review
  generates no `TTL` statement.
- **No usage rule fires on a thin or incomplete record**: fewer than 100
  analyzed queries, or 20% or more unanalyzed.
- **A restricted source reports `unavailable`** when its user cannot read
  system tables, so no base-table metadata leaks.

## Differs from the proposal

- The MCP tool was dropped. No MCP caller can be a global admin, so the tool
  could never return a report. Admins use the web UI or `logchef advisor`
  with an API token.
- The weekly job does not ignore its tick. The usage window ends on the
  tick's day, so a run claimed late after downtime counts no later usage.
- The scheduled refresh is off by default and switched on per source.

## Left out on purpose

- `set` and `minmax` skip indexes. Their gain depends on how values cluster
  inside parts, which metadata and a sample cannot show. `ngrambf_v1` and
  `tokenbf_v1` are deprecated.
- Projections, and a `text` index with the `keyValuePairs` tokenizer.
- Usage from alerts, dashboard panels, exports and MCP queries, which are not
  recorded. The report says so. They are the first input to add next.
- VictoriaLogs and Loki, which have no user-defined schema to tune.
- Rewriting user queries to use a new column.
- Merging usage across several sources that read one table.
- Key advice for `ReplacingMergeTree` and the collapsing, summing and
  aggregating engines, where the sorting key defines which rows merge.
- Compiling LogchefQL `~` to a predicate that a text index serves.

## Source of truth

- User documentation: `docs/src/content/docs/features/schema-advisor.mdx`.
- Rules and thresholds: `internal/advisor/`, one `rule_*.go` file per rule,
  with `internal/advisor/thresholds.go`.
- Build gates on ClickHouse 23.7, 24.1 and 26.8:
  `internal/advisor/gates_integration_test.go`.
- Filter shapes: `internal/advisor/shape.go`, recorded by
  `internal/server/query_shapes.go`.
- Table metadata and target resolution:
  `internal/datasource/clickhouse_schema_advisor.go`.
- Analysis run, limits and the weekly job: `internal/core/schema_advisor.go`,
  `internal/core/schema_advisor_schedule.go`.
- Stores: `internal/store/storetest/query_shapes.go`,
  `internal/store/storetest/schema_advisor.go`.
- CLI: `cli/crates/logchef-cli/src/commands/advisor.rs`.
