# RFC 0005: LogchefQL aggregations

Status: Implemented (v2.8.0)
Date: 2026-11-15
Authors: Karan Sharma

This is the record of a shipped design. The code is the source of truth. The
full proposal is in Git history:
`git show 01fe112d:rfcs/0005-logchefql-aggregations.md`. Code comments that
cite a section, a claim or the construct table of this RFC refer to that text.

## Decisions

- LogchefQL has one aggregation pipe after the filter, with optional `sort`
  and `limit` stages: `level=error | count() by service`. The same text
  compiles to ClickHouse SQL and to LogsQL.
- The result is the frame of RFC 0003 from the existing
  `POST /logchefql/query`. There is no second endpoint or result path.
- The compile path denies by default. A caller that can show an aggregated
  result sets `AllowAggregation`. Every other path (live tail, windowed
  search, field values, the histogram) fails with `AGGREGATION_NOT_ALLOWED`.
- A provider declares one capability, `logchefql_aggregation`. One
  aggregation compiles to one backend query.
- Where the two backends cannot agree, each has one documented behavior.

## Why

- **One query text, not a stats section in the request.** A saved query, an
  alert, a CLI argument and an MCP call would each need the second field.
- **Pipe stages, not SQL-style clauses or LogsQL spelling.** A later `where`
  stage fits with no grammar break, and the language is tied to no backend.
- **Default deny, not a reject check in each caller.** One forgotten check
  would run an aggregation where log rows are expected, and tail would ignore
  the pipe without a word.
- **`count_distinct` is exact (`uniqExact`).** `uniq` is approximate and
  VictoriaLogs is exact, so one query would give two numbers on the same
  data. A memory limit per aggregation bounds its cost.
- **A query that passes the group or memory bound fails with no rows.** A
  partial aggregation is wrong in every row.
- **Five fixed percentiles.** A general `percentile(f, n)` adds a numeric
  argument to the grammar for a need that five names cover.
- **The server does not fill empty buckets.** That needs `WITH FILL` on
  ClickHouse and has no LogsQL form. The client fills gaps.
- **The provider writes internal column names in LogsQL**, not `rename`
  pipes. An alias that equals a `by` field fails in VictoriaLogs.
- **No LogchefQL parser in TypeScript.** The server validates. The browser
  splits stages and names tokens, and a shared fixture keeps the two in step.

## Left out on purpose

- Arithmetic between aggregates, such as `sum(a) / count()`. A ratio stays a
  native query.
- A filter after the aggregation (`| where count > 100`). The grammar leaves
  room for it.
- Top N series over time with an "Other" series. `count` mode does that.
- More than one aggregation pipe, joins and subqueries.
- A partial-aggregate compile mode. `avg` skips NULL, so `sum` over `count()`
  is not the average, and an alert backtest replays the rule instead.

## Not built

- Aggregations on Loki. The LogQL generator compiles only an alert condition
  (one aggregate, no `by` key) and rejects the rest with
  `AGGREGATION_NOT_SUPPORTED`.

## Source of truth

- User documentation, with the limits and the backend differences:
  `docs/src/content/docs/guide/aggregations.md`.
- Grammar and validation: `internal/logchefql/aggregation.go`. The cases that
  the Go and TypeScript sides both run:
  `internal/logchefql/testdata/aggregation_cases.json`.
- Generators and their goldens: `internal/logchefql/sql_generator.go` with
  `internal/logchefql/sql_aggregation_test.go`,
  `internal/logchefql/logsql_generator.go` with
  `internal/logchefql/logsql_aggregation_test.go`.
- Default deny and the capability: `internal/logchefql/logchefql.go` and
  `internal/datasource/service.go`.
- Group and memory bounds: `internal/clickhouse/result_limits.go`.
- Live backends: `internal/victorialogs/aggregation_integration_test.go`,
  `internal/clickhouse/aggregation_test.go`,
  `internal/server/logchefql_aggregation_test.go` and
  `cli/crates/logchef-cli/tests/aggregation.rs`.
- Editor support: `frontend/src/utils/logchefql/aggregation.ts`.
