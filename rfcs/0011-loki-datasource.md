# RFC 0011: Loki datasource

Status: Implemented (v2.8.0), except the tenant-isolation guide.
Date: 2026-11-15
Authors: Karan Sharma

This is the record of a shipped design. The code is the source of truth. The
full proposal is in Git history:
`git show 01fe112d:rfcs/0011-loki-datasource.md`. Code comments that cite a
section or a unit of this RFC (L10) refer to that text.

## Decisions

- Loki is a third provider behind `datasource.Provider`, built the way
  VictoriaLogs was: a provider package, a LogchefQL generator, a native
  editor mode and a source form. The target is Loki 3.7, and 3.0 is the
  minimum.
- A Loki source is a base URL, an optional tenant fixed at creation, and a
  required default stream selector.
- LogchefQL compiles to LogQL. Native LogQL runs as written: the server adds
  no selector, parser or limit pipe.
- The provider never inspects LogQL text to tell a log query from a metric
  query. It sends every query to `query_range`, and Loki's `resultType`
  decides the path.
- Live tail polls `query_range`.
- Log context is per stream and works only for rows of a LogchefQL query.
- The source selector is a default, not a security boundary. A Loki source
  gives its teams everything the credential and tenant can read.
- The columns are `_time` and `_msg`, so LogchefQL filters and Explorer
  defaults match VictoriaLogs.

## Why

- **No LogQL parser in Go.** The official parser lives in the Loki module,
  which pulls in the Prometheus, Kubernetes and cloud SDK trees. Loki's
  `resultType` and its parse errors give the same answer with no dependency.
  `.golangci.yml` denies the import.
- **No classification by first character.** Loki accepts a parenthesized log
  query, `({app="api"})`, which such a test calls a metric query.
- **The selector is not enforced on native LogQL.** A rewrite without a
  parser misses selectors inside metric expressions, and a filter that works
  most of the time is worse than none, because admins would trust it.
- **Polling, not `/loki/api/v1/tail`.** That endpoint is a WebSocket, rejects
  a multi-tenant header, counts against a low per-tenant limit, and often
  does not pass a proxy.
- **A step is sent on every query.** Loki rejects a range with more than
  11,000 steps before it knows the query kind, for log queries too.
- **The histogram can differ from the search on entries that sit exactly on
  a bucket boundary.** Loki counts over `(t - width, t]`, and a shifted
  evaluation does not survive Loki's time splitting.
- **No log context on native rows.** A native pipeline can drop or rewrite
  the labels that identify a stream, and Logchef cannot see that it did. The
  server proves the stream with a series lookup on every request.
- **The parser is set per source, not detected per field**, and never runs
  on native queries. Detection would make one saved query compile
  differently an hour later.
- **The identity key holds a `principal` name, not a hash of the
  credential.** A token rotation must not change a source's identity.
- **`/index/volume_range` is not the histogram.** It returns bytes and takes
  no line or label filters.
- **The time macros `{{__from}}`, `{{__to}}` and `{{__time_filter}}` are
  rejected in LogQL.** LogQL has no time literal, and the request range
  always applies.

## Left out on purpose

- Exports. Both export paths call the ClickHouse client directly, and
  VictoriaLogs has none for the same reason. A provider-neutral export is
  its own RFC.
- Windowed search. Loki's query frontend already splits a query by time.
- The source activity chart. Loki can count rows only by reading every chunk,
  so the inspection page shows index statistics.
- Extra stream filters. A LogchefQL filter on a stream label already becomes
  a stream matcher.
- Ingestion and the Loki ruler API. Logchef evaluates its own alerts.

## Not built

- The tenant-isolation test and the restricted-sources guide (unit L17). They
  wait for "only global admins link sources to teams" in
  `rfcs/0002-restricted-source-access.md`. Until then a Loki source is for
  teams that may read the whole tenant. A gateway that enforces label
  matchers inside one tenant is not verified.
- LogchefQL aggregations on Loki, beyond the single aggregate of an alert
  condition. The full text has the mapping from each aggregation shape to a
  LogQL metric query, for the RFC that lifts the deferral.

## Source of truth

- User documentation: `docs/src/content/docs/tutorials/loki.mdx` and
  `docs/src/content/docs/guide/logql-queries.md`.
- Provider: `internal/loki/`. Connection config and identity key:
  `pkg/models/loki.go`.
- LogchefQL to LogQL: `internal/logchefql/logql_generator.go` with
  `internal/logchefql/logql_generator_test.go`.
- LogQL template dialect: `internal/template/logql_test.go`.
- Conformance suite that each provider passes against a live backend:
  `internal/datasource/providertest/providertest.go`.
- Live Loki in CI: the `loki-integration` job in
  `.github/workflows/go-tests.yml`, with `internal/loki/integration_test.go`
  and the dev config `dev/loki.yaml`.
