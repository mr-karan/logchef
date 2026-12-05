# RFC 0003: Dashboards v2

Status: Partly implemented (v2.7.0 and v2.8.0). "Not built" lists the rest.
Date: 2026-11-12
Authors: Karan Sharma

This is the record of a shipped design. The code is the source of truth. The
full proposal (28 phases, three reviews) is in Git history:
`git show 67acea18:rfcs/0003-dashboards-v2.md`. Code comments that cite a
section of this RFC by name refer to that text.

It started from a migration of 2 Metabase dashboards and 88 saved questions
into v2.6.1, where sums, trend tiles, charts of query columns, daily buckets,
tabs and date-only variables had no panel form.

## Decisions

1. A panel is a query plus a visualization. Every query returns a frame of
   typed columns and rows, and there is one fetch path.
2. Two query modes. `count` keeps the histogram path, which is cheap and the
   same on every backend. `result` runs the query as written and charts its
   columns.
3. The panel blob is schema 2. The server upgrades a schema 1 blob when it
   reads the row, and no migration rewrites stored blobs. A blob records the
   features it uses, each write declares the features its client understands,
   and the server refuses a write that would drop one.
4. A save is a compare-and-swap on an integer `revision`. A request without
   one gets 428, a stale one 409.
5. Numbers stay exact. Wide integers and decimals keep every digit, and a
   chart that plots an approximation says so.
6. Time binding, intervals and limits are query-language features
   (`{{__from}}`, `{{__interval}}`, the `day` variable type, the LIMIT rule),
   so the Explorer, CLI and MCP get them too.
7. A collection link is a `pin`, which grants nothing, or a `managed` link,
   which delegates edit. Only the item's creator or a global admin creates or
   removes a managed link.

## Why

- **A dashboard never becomes a new way to reach log data.** Panel data flows
  through the team-scoped query endpoints. A server endpoint that runs a
  panel by dashboard id was rejected because it adds a second authorization
  path.
- **Feature names, not a schema number per feature.** A new number would make
  every client need the newest schema to write any dashboard. Features refuse
  only the writes that would drop something. They travel in a header, because
  a script that reads a blob and writes it back would echo a body field.
- **Upgrade on read in Go.** A frontend upgrade means two API shapes with no
  rule for which client gets which. Storing schema 2 on a schema 1 write let
  a stale tab overwrite newer state.
- **A revision, not a finer timestamp.** A timestamp check reads and then
  writes, so two saves can both pass.
- **The server stamps its version into the page** for the reload banner. A
  frontend build constant can disagree with the server across three build
  paths. The page is not reloaded automatically, because that can discard an
  open edit.
- **Count mode stays.** VictoriaLogs has no SQL, and the histogram path
  already folds top-N series and bounds buckets on both backends.
- **A result frame is never summed by key or folded into "Other".** Summing
  two averages is wrong and percentiles cannot be combined, so rows that
  share a key are a panel error that tells the author to group the query.
- **A column's kind comes from the panel's `viz.columns` or the backend's
  declared type, never from sampling values.** On VictoriaLogs
  `customer_id="00123"` parses as a number, and a type that follows the
  values changes between requests. One unparsable cell never turns a whole
  column into doubles.
- **A panel embeds its query** and does not reference a saved query. The blob
  stays self-contained and no reference dangles. The builder copies a saved
  query's text.
- **`day` is a new variable type.** Rendering date-only values from `date`
  would change output for API clients that send them today.
- **Existing saved-query links failed closed.** A link stayed managed only if
  the query's creator or an admin made it. Keeping delegation would have left
  the hole open on every existing link.
- **No chart grammar such as Vega-Lite.** Its validation has no clear bound,
  and column roles cover the corpus.

## Differs from the proposal

Shared editing shipped in v2.8.0 through team roles, not collections. An
owner, admin or editor of every team that the dashboard's query panels use
can edit it, and only the creator and global admins delete it. A panel whose
source the caller cannot reach is locked, for the creator too, and a save
cannot drop a locked panel. The proposal rejected a `team_id` on dashboards
and planned delegation through managed collection links (phases 17 and 18).

## Left out on purpose

- Public or unauthenticated links, and embedding.
- PDF and image export.
- Collapsible sections, annotations, maps, heatmaps, gauges.
- Joins or math across panels, and panels that mix sources.
- Week and month buckets.
- Pixel or color fidelity with Metabase.
- Function macros such as `$__timeFilter(column)`. `{{__time_filter}}` covers
  the source's timestamp column, `{{__from}}` and `{{__to}}` every other.
- Downgrading schema 2 for schema 1 clients.

## Not built

- Text panels and panel descriptions (phase 12).
- Dashboard variables (13). The blob has no variables field.
- Click actions, cross-filter and brush zoom (15). "Open in Explorer" exists.
- A panel limit above 24, the request pool and frame budget (16).
- Dashboards in collections (18) and nested collections (19).
- `viz.combine` and per-series overrides (20).
- `compare.mode = "previous_period"` (21). The validator rejects it.
- Revision history with restore (22).
- CSV per panel, dashboard JSON export and import (24).
- Keyboard shortcuts, undo and redo (25).
- A kiosk view (26), a saved refresh default and a cache age chip (27).
- "Create alert" from a panel (28).
- Removing schema 1 writes.

## Source of truth

- User documentation: `docs/src/content/docs/features/dashboards.md`.
- Schema 2, validation and the feature table: `pkg/models/dashboards_v2.go`,
  held complete by `TestDashboardSchema2FeatureTableComplete`.
- Upgrade from schema 1: `pkg/models/dashboards_upgrade.go`.
- Save contract, redaction, locked panels and edit rights:
  `internal/core/dashboards.go`, with
  `internal/server/dashboard_contract_test.go`,
  `internal/server/dashboard_team_edit_test.go` and
  `internal/store/storetest/dashboard_revisions.go`.
- Link kinds: `internal/core/collection_links_test.go` and
  `internal/store/storetest/links.go`.
- LIMIT rule and truncation: `internal/clickhouse/query_builder.go` and
  `internal/datasource/limit_rule_test.go`.
- Macros and the `day` type: `internal/template/builtins.go` and
  `internal/template/variables.go`.
- Frames and exact numbers: `frontend/src/utils/panelFrame.ts`,
  `frontend/src/utils/exactNumber.ts`, `frontend/src/utils/numberFormat.ts`.
- Reload banner: `frontend/src/components/VersionBanner.vue`.
