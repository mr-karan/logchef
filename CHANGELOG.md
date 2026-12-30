# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added
- Stream filtered audit events to stdout or an NDJSON file with `logchef audit export`.
- Send extra headers, such as a reverse proxy key, with every CLI request. Set them with `logchef auth --header` or `logchef config set header.<NAME>`.
- Inspect accounts, token metadata, settings, query activity and shared content as an operator.
- Manage teams, human memberships and source links from the CLI.
- Schedule schema advice, dismiss or restore findings and export provisioning JSON from the CLI.
- List all sources as an admin, validate connections and manage sources with the CLI.
- Create, update, test and delete notification destinations from the CLI. Read credentials from JSON, a file or stdin.
- Manage scheduled reports in the CLI and get the background run as JSON when sending email.
- Inspect sources, fetch log context and field values, cancel queries and check server capabilities from the CLI.
- The CLI can inspect, create, edit and delete saved queries.
- Manage saved Explorer views and their defaults from the CLI.
- Export and edit whole dashboards from the CLI with revision checks.
- Manage collections, saved query links, member roles and team sharing with the CLI.
- Create, inspect and revoke query share links from the CLI.
- Send an `Idempotency-Key` header on create and send requests to retry
  them for 24 hours without creating a second object or sending twice.
  `GET /api/v1/meta` advertises `capabilities.idempotency_keys`.

### Fixed
- On ClickHouse, `~` and `!~` now ignore case for non-ASCII letters too, so
  `body~"MÜLLER"` matches "Müller". ([#540](https://github.com/mr-karan/logchef/issues/540))
- On ClickHouse sources, `logchef find` now ignores case for non-ASCII letters
  too, so `logchef find "MÜLLER"` finds "Müller". SQL that the AI assistant
  writes is told to do the same.
  ([#540](https://github.com/mr-karan/logchef/issues/540))
- When external email settings block a report and nobody receives it,
  Logchef marks the run as skipped and emails the owner. These skips no
  longer count toward the failures that pause a report. Eligible internal
  recipients still receive their copies.

## [2.11.1] - 2026-12-30

This patch fixes Ask Chef answers that ended without any text. There are no
database migrations and no config changes.

### Fixed
- Ask Chef no longer ends with "Answer cut off at the length limit" and no
  answer when the model thinks for a while first. That hidden thinking counts
  towards the length limit of a model call, which is now 8,192 tokens instead
  of 2,048.
- Ask Chef answers with what it has when slow queries use up its time. It starts
  no new tool calls after 2 minutes and has 3 minutes in total. Before, it
  stopped after 2 minutes, often without an answer.

## [2.11.0] - 2026-12-27

### Check before you upgrade

- **No database migration.** The metadata database stays at version 62 (SQLite)
  or 36 (Postgres), so you can go back to 2.10.0 on the same database. 2.10.0
  ignores the histogram grouping in saved views and share links, and editing such
  a view there removes its grouping. After going back, reload Explorer pages that
  are still open, or they cannot save a view or make a share link.
- **Explorer histograms start grouped by severity** on ClickHouse and
  VictoriaLogs sources with a severity field, until someone picks another field
  or **No Grouping**. It is still one query per search, but a heavier one: in our
  tests 75 ms instead of 34 ms for 9.2 million rows in ClickHouse, and 25 ms
  instead of 6 ms in VictoriaLogs.
- **A server can evaluate up to twice as many alert rules at once** while some of
  them take longer than 2 seconds: 8 instead of 4 by default. If that is too much
  for your log database, halve `[alerts] max_concurrent_evaluations`.
- **This upgrade can still send an alert twice.** The version that you stop does
  not wait for a notification that it is sending. From 2.11.0 on, a restart gives
  it up to 3 seconds.
- **Scripts that wait for the health endpoint:** it now answers before
  VictoriaLogs and Loki sources are checked, so such a source can show as
  disconnected for a moment after the start.
- **A live tail on a very busy source can miss rows that arrive late.** It
  remembers the last 25,000 matching rows. With the default
  `[tail] lookback_margin` of 5 seconds, that is reached above 5,000 matching rows
  per second.

### Added

- The Explorer remembers the histogram's **Group By** field for each source in
  this browser, including **No Grouping**. Before, every page load and source
  change reset it. Saved views and share links can hold the grouping too, as
  `group_by`.

### Changed

- Slow alert rules no longer delay the others. A rule whose evaluation takes
  longer than 2 seconds runs in slots of its own, as many as
  `[alerts] max_concurrent_evaluations`, so a replica can run up to twice that
  many evaluations at once while rules are slow.
- The Explorer histogram groups by the source's severity field until you pick
  another **Group By** field or **No Grouping**. This applies to ClickHouse and
  VictoriaLogs. Loki sources start with no grouping, because a grouped Loki
  histogram needs extra queries.
- A ClickHouse live tail whose filter matches nothing no longer rereads its
  whole session on every poll. While a tail is idle, a row that arrives much
  later than usual can take a few more polls to appear: up to 4 seconds more for
  a row 30 seconds late, up to 32 seconds for one 2 minutes late.
- The server starts without waiting for VictoriaLogs and Loki sources. Before,
  each source that did not answer delayed the UI, API, alerts and health
  endpoint by 5 seconds. A source shows as disconnected until its first health
  check, which runs right after the start. Sources that provisioning creates are
  still checked once before the server starts.

### Fixed

- An alert evaluation that a restart cuts off while it saves its result runs again
  after the restart. Before, that evaluation was skipped.
- A ClickHouse live tail no longer shows rows twice when more than 10,000
  matching rows fall inside `[tail] lookback_margin`, for example in a burst.
  Above 25,000 it stops looking for late rows further back instead.
- A Grafana Loki live tail no longer uses more and more memory with a long
  `[tail] lookback_margin` on a busy source. It has the same limit of 25,000 rows.
- The Explorer histogram no longer draws a thin bar for a group that has no logs
  in a time bucket.
- A restart no longer cuts off a notification that is being sent. The server
  gives it up to 3 seconds to finish. Before, the receiver could get the same
  alert twice.
- The Silences, Destinations and Reports pages show only the error and a Retry
  button when their list fails to load. Silences and Destinations also said that
  nothing exists yet, and Reports showed no error.

## [2.10.0] - 2026-12-26

### Check before you upgrade

- **No database migration.** The metadata database stays at version 62 (SQLite)
  or 36 (Postgres), so you can go back to 2.9.0 on the same database.
- **Look for alert rules with a threshold of 0 that nobody meant to set.** Saving
  a rule with an empty threshold used to store 0. The upgrade does not change
  stored rules. In the web UI, look for a 0 in the **Condition** column of
  **Alert Rules**, or run this on the metadata database:
  `SELECT id, name, threshold_operator FROM alerts WHERE threshold_value = 0`.
  The API still stores 0 when `threshold_value` is missing.
- **A restart can send an alert twice.** If Logchef stops while it sends an alert
  to a webhook, it sends that alert again after about 30 seconds. Both copies
  have the same `Logchef-Delivery-Id` header, so a receiver can drop the second.
  Earlier versions do this too.
- **Scripts that rename teams:** `PUT /api/v1/teams/{id}` without `description`
  now keeps the description. Send an empty `description` to clear it.
- **Scripts that read the audit log:** a LogchefQL query with a syntax error no
  longer writes a `query.run` event.
- **Scripts that use the CLI**, when you move to CLI 0.7.0:
  - `logchef find` stops with exit code 2 when it cannot read `--since`. It used
    to search a different window.
  - A command whose reader stops early, such as `logchef query … | head -1`,
    exits with 141.
  - When names differ only in case, the CLI takes the exact spelling. If none
    matches exactly, output version 1 warns and takes the first match, and output
    version 2 stops with exit code 6.
  - The SQL that `logchef query --dry-run` prints for ClickHouse ends with a
    `LIMIT`.

### Changed

- Dashboard auto-refresh pauses while the browser tab is hidden and refreshes
  once on return if an interval has passed. It no longer cancels a refresh that
  is still running.
- Dashboard auto-refresh no longer requests a panel again while its cached result
  is still current. The refresh button always requests every panel.
- Explorer skips the histogram query while the chart is hidden, and loads it for
  the results on screen when you open the chart. Windowed VictoriaLogs searches
  still count while the chart is hidden.
- Leaving Explorer during a download cancels the export on the server, so the
  query stops and the next download can start at once. Switching source during
  a download no longer makes it fail.
- The web UI serves its Geist font itself and no longer contacts Google Fonts.
  Pages now load without delay on networks that block Google.
- A VictoriaLogs or Loki source that stays down logs one warning when it fails
  and one line when it recovers, not a warning every 30 seconds. Repeated
  failures are logged at debug level.
- Pressing Run in the Explorer sends one request for a LogchefQL query, not a
  syntax check and then the query. Failed LogchefQL queries show their error
  without the "LogchefQL query error:" prefix.
- A LogchefQL query with a syntax error sent to the query API no longer writes a
  `query.run` audit event or counts as a failed query. This also applies to the
  CLI and API tokens. Every other failed query is still recorded.
- MCP tools and AI query generation send JSON without indentation, so models
  read fewer tokens and Ask Chef fits more field values in one tool result.

### Fixed

- Clicking a value made only of digits in the Explorer sidebar filters on that
  exact value. Before, `0123` became `123` and long IDs were rounded, so the
  filter found the wrong logs or none.
- Names such as `svc-12` in Explorer results are no longer shown as a date.
- Sidebar field values load for a VictoriaLogs source with the optimizer on when
  some logs lack the field. Those logs are counted as `(empty)`.
- Opening `/logs` or `/settings` shows the Explorer or your profile, not a Not
  Found page.
- A link with a time range past the year 9999 opens with the default range
  instead of `NaN` dates and an "Invalid time value" error.
- Saving an alert with an empty threshold no longer stores 0. The form asks for
  a value, and a typed 0 still works.
- The Sources, Teams, People, Service Tokens, Dashboards and Alerts pages show an
  error with a Retry button when their list fails to load. They used to say that
  nothing exists yet.
- Renaming a team through the API with only `name` keeps its description. It used
  to be erased. Send an empty `description` to clear it.
- Every copy button works when Logchef is opened over plain HTTP, including the
  one for a new service or API token.
- A new token stays on screen until you close it with a button. Clicking outside
  the dialog or pressing Escape no longer hides a secret that is shown only once.
- Pressing Enter twice, or double-clicking Create, no longer makes a second token
  or service account.
- The server still removes expired sessions and expired sign-in data of
  connected apps when it cannot read the list of expired exports. Before, that
  cleanup was skipped until the list could be read again.
- Editing a dashboard panel during a refresh no longer lets the old query's
  result replace the new one.
- When the metadata database fails, the service account and collection member
  requests answer with a server error. Before, they said the account was not
  found, or showed the raw database error.
- A LogchefQL variable right after a backslash in quotes keeps its value. Before,
  `"\{{name}}"` turned a value such as `name` into a line break and `ame`.
- CSV downloads and report attachments write large decimal numbers in full, such
  as `123456789`. They used to be written as `1.23456789e+08`.
- The alert list shows how often a rule runs exactly, such as `30s` or `1h 30m`.
  It used to round 30 seconds to `1m` and 90 minutes to `2h`. A backtest also
  shows the seconds in its firing time.
- The error for a query timeout that is too long names the real limit, 3600
  seconds. It used to say 300.
- The variable settings show the current value of a number variable set to 0. It
  used to be blank.
- The date and time picker for variables does not apply a day that does not exist,
  such as 31 February, or an hour such as 25:00. It used to change them to a
  later date without a warning.
- Shortened counts in Explorer, in autocomplete and in the CLI histogram move to
  the next unit when they round up. 999,999 shows as `1.0M`, not `1000.0K`, and a
  billion shows as `1.0B`.
- A dashboard chart with only negative values ends at zero. It used to leave an
  empty band above it.
- MCP and Ask Chef say that `get_log_context` works on ClickHouse and Loki
  sources only. On a VictoriaLogs source the error names `query_logchefql` with
  a short time range as the alternative.
- On Postgres, collection items show who created the query, not "Unknown".
- MCP `get_alert_history` applies `since` and `status` to an alert's whole
  history. It looked at the newest 500 episodes only and missed older matches.
- Reports show dates in `LowCardinality(Nullable(Date))` columns as dates, not as
  full timestamps.
- The TTL and data retention of a ClickHouse source leave out `TO DISK` and
  `TO VOLUME` rules, which move data, and no longer include table settings.
- A chat or webhook notification keeps all five tries when the server stops just
  before it is sent. It could lose one without sending anything.

### CLI 0.7.0

The CLI has its own release and works with older servers.

- The CLI waits 6 hours before it retries a failed update check. On networks
  that block GitHub, commands no longer pause for up to 1.5 seconds each time.
- `logchef find` searches a source that several teams share once, not once per
  team, and fetches samples only for the columns that matched.
- `logchef find` searches 3 sources at once by default, not 4, to stay within the
  server's default query limit per user. It names the samples it could not fetch.
- `logchef query --dry-run` no longer runs the query. It asks the server only to
  translate the LogchefQL. ClickHouse SQL now ends with the `LIMIT` from
  `--limit`.
- The CLI accepts gzip responses, so query results and `sql --stream` rows use
  less bandwidth. CSV export downloads and live tail stay uncompressed.
- The CLI's prompts for a team, source or collection could use a different one
  whose name is the start of the name you picked: picking `api-prod` could query
  `api`. They now use the entry you pick.
- When two teams, sources or saved queries have names that differ only in case,
  the CLI picks the one spelled exactly as you typed it. If none is, output
  version 1 still uses the first match, and now prints a warning that names it.
- `logchef find --since 30s` and `--since 1y` searched the last 24 minutes of
  ClickHouse sources. `find` now searches the window you give, in seconds up to
  years, and stops with an error when it cannot read the value.
- The `teams`, `sources`, `collections`, `saved-queries`, `history` and
  `config list` tables no longer crash on long names or descriptions with
  non-English letters. Shortened text now ends in `…`.
- CLI commands piped into a reader that stops early, such as
  `logchef query … | head -1`, end quietly instead of with a panic message.
  The exit status is 141, as for other command-line tools.
- The CLI's text output shows a list as `tags=["a",1]`, not in an internal
  notation. `logchef saved-queries … --show-sql` shows why a query cannot be
  translated in the server's words.

## [2.9.0] - 2026-12-17

### Breaking

- **Account, token, and settings changes require a browser session.** The 14
  affected API operations cover creating and revoking personal and service-account
  tokens, creating and deleting service accounts, changing their team memberships,
  creating, updating and deleting users, setting user passwords, and updating or
  deleting system settings. Bearer credentials, including `*` API tokens, receive
  HTTP 401 `session_required`. The shared team-member routes return HTTP 403
  `session_required` for bearer writes that target a service account. The
  `tokens:write`, `users:write`, and `settings:write` scopes are retired for new
  tokens. Existing tokens retain their other permissions, including scoped reads.
- **Only owners and editors can change shared collections.** Members can no
  longer add queries or remove pins; they can still read and run queries. Query
  creators and global admins acting through a browser session or API token can
  remove a managed link from any collection role. Removing the link keeps the
  saved query.

### Upgrade notes

- **Metadata migrations.** Back up the metadata database before upgrading.
  SQLite moves to version 62 and Postgres to version 36.
- **Move affected scripts to the web UI.** Rotate service-account tokens in
  **Admin → Service Tokens**. Session-only writes require a matching browser
  `Origin` and `Content-Type: application/json` for `POST`, `PUT`, `PATCH`, or
  requests with a body. Set `server.public_url` if a reverse proxy rewrites
  `Host`, or `server.browser_url` if the browser uses a different origin.
  Declarative TOML provisioning remains available for teams, sources, and the
  bootstrap admin.
- **Audit writes.** Configuration and access changes now commit with their
  audit events. An audit failure rolls back the change and returns HTTP 503
  without `Retry-After`. Startup also stops if provisioning or admin setup
  cannot record an event. A failed provisioning run rolls back in full.
  Changes to `auth.local.admin_password` now record `user_password.set`.
  Sign-in remains available during audit outages. If a write fails, restore
  audit storage before retrying. The new
  `logchef_audit_invariant_violations_total` metric counts a successful
  request that lacked a required audit event. See
  [When an audit write fails](https://logchef.app/operations/audit-log/#when-an-audit-write-fails).
- **Source updates.** If another request saves a source during your update,
  the update can return HTTP 409. Reload the source before retrying.
  VictoriaLogs and Loki check new connections before saving, and the server
  applies connection changes after commit. If initialization then fails,
  the saved source can show as disconnected.
- **Postgres encoding.** Use a UTF-8 metadata database. Check the encoding
  with `SHOW server_encoding`. A `SQL_ASCII` database can cut dashboard
  names mid-character. See
  [Database backends](https://logchef.app/operations/database-backends/).
- **Default AI model.** The OpenAI provider and Helm now default to
  `gpt-6-luna`, including when a custom endpoint has no model configured.
  The upgrade migrates an exact stored `gpt-4o` model when the stored base
  URL is blank or is an OpenAI `/v1` URL, including regional endpoints.
  Custom endpoints and model variants keep their stored values.
  OpenAI shuts `gpt-4o` down on its API on 14 January 2027, so update any
  remaining `gpt-4o` pins before then in System Settings, config,
  `LOGCHEF_AI__MODEL`, or Helm. Check `ai.ask_chef_model` separately because
  the migration only updates `ai.model`.
  The OpenAI provider now sends `ai.reasoning_effort` to reasoning models
  (`gpt-5*`, `gpt-6*`, `o1*`, `o3*`, `o4*`) and ignores it for others. It
  defaults to `none` for `gpt-6-luna` on OpenAI's API so the request keeps
  its temperature; any other effort drops temperature. For another
  reasoning model, such as `gpt-6-sol`, set `ai.reasoning_effort` yourself,
  because its default effort is not `none` and it may reject temperature.
  Thanks to [@samarthputhraya](https://github.com/samarthputhraya)
  for reporting [#401](https://github.com/mr-karan/logchef/issues/401).

### Added

- **CLI output version 2 and deterministic exit codes.** Opt in with
  `--output-version 2` or `LOGCHEF_OUTPUT_VERSION=2`. V2 gives fixed exit codes
  `0`–`8`, structured JSON errors on stdout with a summary on stderr,
  `{"items","next_cursor"}` for `audit list` (which adds `--cursor` and
  `--all`), and one `{"action","dry_run","data","changes"}` shape for alert and
  silence writes. `--id` and `--name` say whether an argument is an ID or a
  name in `alerts`, `saved-queries`, `collections`, and `advisor`. Default v1
  output and exit codes stay the same, with four small exceptions: `--quiet`
  also hides warning and note lines (and `tail` reconnect lines); `alerts get
  abc` and the other alert subcommands look up a name (exit `1`) instead of
  failing argument parsing (exit `2`); `saved-queries -S` and `tail -S` also
  match VictoriaLogs and Loki base URLs; and a connection dropped mid-stream in
  `sql --stream` or a CSV export reports `error_type` `network_error` instead
  of `invalid_input`. Needs CLI `0.6.0` or later.
- **Temporary OAuth write grants for alert writes.** The
  `logchef auth --allow-writes alerts` option ships in CLI `0.6.0`. Opt in on the consent screen. Grants expire after `24h` by
  default, configurable up to `72h` with `auth.oauth.write_grant_ttl`. Revoke
  write access in **Connected Apps** while keeping read access. The CLI shows grants and expiry in `whoami`, `doctor`, and
  `auth --status`. Admins can disable write grants with `auth.oauth.allow_writes`
  or `oauth.writes_enabled`. Dynamically registered clients also need
  `oauth.allow_dcr_writes`, which defaults to `false`. MCP tools stay read-only
  in this release.
- **Server-side alert rule previews.** Added `POST /api/v1/alerts/preview` and
  `PUT /api/v1/alerts/:alertID/preview`. Preview a rule after the same validation
  and permission checks as a save, without saving the rule or sending
  notifications. `GET /api/v1/meta` advertises `capabilities.alert_dry_run`.
- **CLI alert rule and silence write commands.** Added `logchef alerts get`,
  `create`, `update`, `delete`, `pause`, `resume`, `resolve`, `history`, and
  `instances`, plus `logchef silences create`, `update`, and `delete`. API
  tokens need `alerts:write` for writes and previews and `alerts:read` for
  rule lookups and test evaluations. An OAuth `alerts:write` grant covers
  creating and editing rules without outside notification destinations, including
  `pause`, `resume`, and `--dry-run` for `alerts create` and `alerts update`. Deleting
  or resolving alerts and writing silences require an API token with
  `alerts:write` in the CLI. New rules are paused by default when `is_active` is
  omitted. `create` checks for duplicate names (`--if-not-exists` /
  `--allow-duplicate`), and non-interactive deletes require `--yes`. Ships in
  CLI `0.6.0`.
- **CLI JSON errors for every command.** With `--output json` or `jsonl`, any
  command failure in default output version 1 writes a JSON error object
  (`message`, `status`, `error_type`) to stderr. Scripts that read errors from
  stderr in JSON mode should parse that object.
- **Helm standalone preset (no Altinity operator, no Dex).** Added
  `clickhouse.mode: standalone` (single-node StatefulSet + PVC + Service +
  memory-capped ClickHouse 26.8 config and 10-column OTEL schema), optional
  Vector collector (`vector.enabled`), `logchef.localAuth`, declarative
  `logchef.provisioning` ConfigMap, conditional `[oidc]` rendering, and
  `deployment/helm/values-standalone.yaml`. Existing `operator` mode installs
  remain unchanged.
- **Zero-click self-hosted Docker Compose starter.** Rewrote `deployment/docker/`
  into a self-hosted stack with Logchef local auth (`[auth.local]`), declarative
  provisioning (`Default` team and `Logs` ClickHouse source), memory-capped
  ClickHouse 26.8+ (`default.logs` with `text` index and configurable TTL), and
  Vector ingesting OTLP/gRPC, OTLP/HTTP, JSON/NDJSON HTTP, and Syslog (TCP+UDP).
  Compose refuses to start until required secrets are set in `.env`. Moved the
  previous Dex + synthetic-syslog demo stack to `deployment/demo/`.
- **Install the CLI's agent skills.** `logchef skills install` writes the
  bundled `core` and `setup` skills into `~/.claude/skills` and
  `~/.agents/skills`, into the current repository with `--project`, or into
  any directory with `--dir`. Run it again after a CLI upgrade to refresh the
  copies it installed. It leaves folders, symlinks and Windows junctions it
  did not create alone unless you pass `--force`, and `--dry-run` shows what
  it would change. Ships in CLI `0.6.0`.
- **Prometheus Alertmanager destinations.** Send alert groups to up to five
  Alertmanager URLs with optional basic or bearer authentication and extra
  labels. Logchef refreshes firing alerts and sends their resolutions.
  The destinations page shows failures on the latest delivery, including
  when only some Alertmanager URLs accepted the alert, and so does the alert's
  history. See
  [Alertmanager](https://logchef.app/features/alerting/#alertmanager).
- **Local passwords.** With local authentication enabled, admins can set a
  password when adding a user, and set or reset it later from the user list.
  Both password endpoints require a same-origin browser session. API tokens
  receive HTTP 401 `session_required`. An admin reset ends all the user's
  sessions. Users can change their own password in **Settings → Password**,
  which ends their other sessions. API tokens stay valid, and the bootstrap
  admin's password stays in config. The audit log records password changes
  without the password. New endpoints: `POST /api/v1/admin/users/{id}/password`
  and `PUT /api/v1/me/password`; `POST /api/v1/admin/users` accepts an
  optional `password`. See
  [Passwords for other users](https://logchef.app/getting-started/configuration/#passwords-for-other-users)
  ([#383](https://github.com/mr-karan/logchef/issues/383)).
- **Release checks.** Stable builds check for updates about once a day and
  show newer releases to global admins in the Admin overview. The check
  sends one HTTPS GET to `https://updates.logchef.app/v1/latest.json` with
  `User-Agent: Logchef/<version>` and sends no installation ID, hostname, or
  usage data. The maintainers use Cloudflare's aggregate traffic statistics.
  To opt out, set `check_updates = false` under `[server]`, set
  `LOGCHEF_SERVER__CHECK_UPDATES=false`, or set
  `logchef.config.server.check_updates: false` in Helm values. Global admins
  can read the cached result at `GET /api/v1/admin/update-status` in a browser
  session. See [Update checks and privacy](https://logchef.app/getting-started/configuration/#update-checks-and-privacy).
- Search the Explorer's **Table Columns** list by name. **Select All**
  applies to the matching columns. Thanks to
  [@zubkovWork](https://github.com/zubkovWork) ([#391](https://github.com/mr-karan/logchef/pull/391)).
- Search all of your retained query history (up to 200 entries) by query text,
  source, or language. Expand long queries to read them in full and use the
  separate **Run query again** button to run an entry.
- Filter native LogsQL queries from Explorer cells (right-click menu),
  expanded rows (+ and −), and sidebar values (click to include, − to
  exclude). Cell and row filters apply after
  existing pipes, so they can use the values shown in results. Sidebar filters
  apply before the pipes to match stored values. Thanks to
  [@nitzan-tz](https://github.com/nitzan-tz) ([#406](https://github.com/mr-karan/logchef/pull/406)).
- The Fields sidebar lists filter fields from LogchefQL and native LogsQL
  first, under **In query**. Thanks to
  [@nitzan-tz](https://github.com/nitzan-tz) ([#407](https://github.com/mr-karan/logchef/pull/407)).
- The Fields sidebar puts fields with no values in the loaded rows in a
  collapsed **Not in results** group
  ([#395](https://github.com/mr-karan/logchef/issues/395)).
- Show or hide columns from the Fields sidebar, or hide a column from
  its header menu with a right-click or Shift+F10. Thanks to
  [@nitzan-tz](https://github.com/nitzan-tz) ([#408](https://github.com/mr-karan/logchef/pull/408)).
- Reorder dashboard table columns in the panel builder by dragging them or
  using their arrow buttons. Thanks to
  [@nitzan-tz](https://github.com/nitzan-tz) ([#409](https://github.com/mr-karan/logchef/pull/409)).

### Changed

- **CLI team and source lookup under output version 2.** A team or source name
  that matches several entries, ignoring case, fails with exit `6` and lists
  their IDs, including when the lookup is served from the local cache. Output
  version 1 still picks the first match.
- The legacy `logchef collections` command prints a deprecation notice to
  stderr. Use `logchef saved-queries` for saved queries.
- Postgres 18 is supported as a metadata database: CI runs the
  Postgres-backed tests on Postgres 17 and 18.
- The Library's **Links that lost delegation** report is now **Pins in
  shared collections**. It explains that it lists every pin in a shared
  collection, including pins added after the upgrade that introduced link
  types. It identifies legacy queries with no creator.

### Removed

- Removed the public `/swagger/*` endpoint and its outdated API documentation.

### Fixed

- A LogchefQL filter on a quoted dotted column such as `"http.status_code"=200`
  now marks that column, not `http`, as in the query in the Fields sidebar.
- ClickHouse substring filters work on Map values whose Enum labels contain
  parentheses or quotes.
- Grouped ClickHouse alerts keep distinct groups when their values contain
  malformed UTF-8.
- Alert backtests evaluate through the reported end time and report the share
  of the range their queries read.
- A disconnected export client releases its ClickHouse connection, so the
  server can close the old connection pool after a source is edited or deleted.
- Team source details show an unreachable ClickHouse source as disconnected
  after its connection settings change on another replica.
- Replicas open newly added ClickHouse sources and pick up connection edits and deletions for ClickHouse, Loki, and VictoriaLogs without restarting.
- A background job that fails on its own, for example an alert evaluation
  that hits its timeout, is recorded as failed even when the server begins
  shutting down before the job returns. The run was handed back, so another
  replica could run the same tick again and an alert could record the error
  twice. On SQLite, a transaction cut short by shutdown now reports the
  cancellation, so a scheduled report interrupted that way is handed back
  instead of skipped.
- On Postgres 18, deleting a notification destination that an alert rule
  still uses returns HTTP 409 Conflict.
- **Add User** saves the selected status. A user created as inactive stays
  inactive even when you set a password.
- CSV exports write an empty cell for a null timestamp and use RFC 3339
  for non-null timestamps from nullable columns.
- Query creators and global admins using a browser session can delete a saved
  query from the Library or Explorer. Deleting it in Explorer keeps the editor
  text.
- Fixed older SQLite and Postgres schema rollbacks. SQLite now refuses to
  roll back the multi-backend source migration while VictoriaLogs or Loki
  sources exist, and the legacy query type rollback preserves saved query
  and alert ID sequences.

### Security

- Delegated actions from OAuth sign-ins, Ask Chef, and scheduled reports now
  follow the user's team and ownership permissions even for global admins.
  OAuth writes require permission for the individual action as well as the right
  scope. Global admins can save dashboard reports only for dashboards in their
  teams, matching the permissions used when the reports run.
- A failed Alertmanager delivery no longer keeps the Alertmanager's response
  body in the server log or the rule's delivery history, for any destination.
  The error names each failed host with its HTTP status or request error. To
  see why an Alertmanager refused an alert, check that Alertmanager's logs.
- The server and web app reject sign-in redirect paths containing ASCII
  control characters, preventing redirects to another site after sign-in.
  Thanks to [@b2pacific](https://github.com/b2pacific)
  ([#442](https://github.com/mr-karan/logchef/pull/442)).

## [2.8.3] - 2026-11-26

Read-only agent onboarding tools (alert test/backtest, dashboards, silences,
collections, destinations, and the `logchef-setup` skill), streamlined admin
People and collection member management, ClickHouse default text index, and
alert/ClickHouse query diagnostics fixes. No migrations: upgrade in place from
v2.8.0, v2.8.1 or v2.8.2.

### Added

- Admin People view with a teams column, filters, user detail drawer, inline
  team role editing, multi-select member picker, and `PUT /teams/:teamID/members/:userID`
  for changing a team member's role.
- Collection owners can invite members without global admin rights and change a
  collection member's role, plus a streamlined Save Query dialog.
- Default ClickHouse log table creation now uses ClickHouse's native text
  index on the log body.

- MCP tools `test_alert`, `backtest_alert`, `list_alert_silences`,
  `list_collections` and `list_destinations`.
- CLI commands `logchef alerts list`, `alerts test`, `alerts backtest`,
  `silences list` and `destinations list`. `test` and `backtest` read the rule
  as JSON from a file or stdin and save nothing.
- `destinations:read` is an OAuth scope. An OAuth client, such as `logchef
  auth` or MCP, lists each destination it may use without its recipients,
  receiver URL or key. A client connected before this release must sign in
  again to get it.
- LogchefQL translation returns `warnings`. A dotted path on a String column
  ordered against a quoted number (`msg.latency_ms > "500"`) gets one:
  `JSONExtractString` returns a JSON number as text, so the comparison orders
  text. `logchef explain` and the MCP `translate_logchefql` tool show it.
- On a dotted path on a String column, an unquoted number compares as a number
  in an ordering (`msg.latency_ms > 500` reads
  `toFloat64OrNull(JSONExtractString(...))`) and as text with `=` and `!=`
  (`msg.status = 400` matches the JSON number 400). Before, both were refused.
- `logchef doctor` reports the read scopes that a `logchef auth` sign-in
  lacks.
- `logchef find --concurrency` sets how many sources are searched at once.
- `dashboards:read` is an OAuth scope, with the MCP tools `list_dashboards`
  and `get_dashboard` and the CLI command `logchef dashboards list`. An OAuth
  caller sees the dashboards its user sees as a team member, with panels on
  sources it cannot reach locked; an admin's OAuth token gets no admin
  bypass. A client connected before this release must sign in again to get
  the scope.
- The `logchef-setup` skill proposes and creates one overview dashboard per
  app, and a scheduled report can email it. A test checks the skill's
  example dashboard against the schema 2 validator and its features header.
- The `logchef-setup` skill, also bundled as `logchef skills get setup`,
  walks a coding agent through setting up Logchef for an app from its
  repository: it finds the production source, measures volume and noise,
  proposes saved queries, a collection, views, alert rules backtested on real
  data, silences and scheduled reports, and creates only what the user
  confirms.
- Alert backtests replay a past window: `end_time` in `POST /alerts/backtest`
  and MCP `backtest_alert`, and `--end` or `--from`/`--to` in `logchef alerts
  backtest`. The result carries `warnings` that say how much of the range the
  120-evaluation budget reads, `summary.empty_result_episodes` for a grouped
  rule's whole-result no-data episodes, and each group's `min_value`.
- MCP `backtest_alert` returns only the evaluations where the status changed
  unless `include_series` is set. MCP `get_alert_history` takes `limit`
  (default 20, at most 100), `since` and `status`, and states the rule's query
  once instead of in every episode.
- The alert test warns about a ClickHouse query that reads the current time,
  which a backtest refuses, and about a value column not named `value`.
- `logchef explain` takes `-s`/`--since` or `--from`/`--to`, and `logchef sql`
  takes `-l` for its row limit.

### Changed

- `POST /api/v1/alerts/test` and `/alerts/backtest` need `alerts:read`
  instead of `alerts:write`: they save nothing and send nothing. A token with
  `alerts:write` and no `alerts:read` can no longer call them.
- A condition rule may leave out `condition_json`; the server takes the
  filter in front of the aggregation pipe.
- A 403 for a missing scope names the scope. For an OAuth caller it asks for
  a new sign-in, and the `insufficient_scope` challenge carries `scope=`.
  The CLI turns it into the command to run, or into a hint to use an API
  token with the scope.
- `logchef sql --dry-run` fills `{{__time_filter}}`, `{{__from}}`, `{{__to}}`,
  `{{__timezone}}`, and with `--interval` `{{__interval}}` and
  `{{__interval_s}}`, the way the server does on a ClickHouse source.
- `logchef alerts backtest` prints the replayed range in the effective
  timezone and names it, lists each firing or no-data episode's start and end
  (up to 20), and rounds coverage as the server's warning does, so the two
  agree.
- `get_all_field_dimensions` and `GET .../fields/values` list a ClickHouse
  field whose query timed out or failed with an `error` and empty values.
  Before, the field was left out, as if it did not exist.
- CLI messages that ask for an API token say where to create one: the user
  menu > Profile > API tokens (`/settings/profile`).
- A backtest that ends now ends at a multiple of the step since the Unix
  epoch, so a rerun reads the same windows and catches the same bursts. One
  with `end_time` evaluates at that instant.
- The alert test lists the groups closest to firing first, lowest for `lt`
  and `lte` and highest for `gt` and `gte`, and `value` is the first one's.
- `get_all_field_dimensions` and the field sidebar leave out log-body columns
  (`msg`, `message`, `body`, `log`, `_msg`, `raw` and similar) on ClickHouse:
  their top values are whole log lines and cost a distinct count over every
  body. A field asked for by name still returns its values.
- MCP `get_alert_history` returns `{"alert": ..., "history": [...]}` instead of
  a bare list.

### Fixed

- `logchef views list` and other commands under a sign-in made before the
  server ran v2.8.0 failed with "API token does not have the required scope"
  and no way forward. The error now names `saved_views:read` and the `logchef auth`
  command to run.
- `logchef find` without `-t` or `-S` could run for minutes with no output.
  Each source now has a deadline, a slow or failing source is skipped and
  named, and the matches from the others print.
- `logchef sql -s` put the time filter on the outer query of
  `SELECT ... FROM (SELECT ... FROM table) HAVING ...`, which failed with
  `Missing columns: '_timestamp'`. The filter now goes into the subquery that
  reads the table.
- `logchef alerts test` and `alerts backtest` crashed on `"warnings": null`
  from servers up to v2.8.2, in text and `--output json`. The CLI reads null
  lists as empty and prints JSON without parsing it, and the server now sends
  an empty list.
- A NULL value in a ClickHouse SQL rule, such as `max()` over no row, failed
  the evaluation, so a firing group kept firing. It is now no data and follows
  the no-data policy.
- A 403 for a scope no OAuth sign-in can hold, such as `reports:read`, told an
  OAuth caller to sign in again. It now says to use an API token, and the CLI
  prints that once.
- A ClickHouse query that failed with an error such as an invalid `WITH FILL`
  (code 475), an ambiguous identifier or a cyclic alias answered only "Failed
  to query logs". These diagnostics now come back as a 400 with ClickHouse's
  message, and any other ClickHouse error adds its code, such as "Failed to
  query logs (ClickHouse error code 49)", without the message, which can name
  a server.
- `logchef alerts test` on an ungrouped rule got `"samples": null`; the server
  now sends an empty list.


## [2.8.2] - 2026-11-23

Fixes for rough edges found while recording the v2.8.0 launch videos. No
migrations: upgrade in place from v2.8.0 or v2.8.1.

### Fixed

- Choosing a value in the Explorer field sidebar, a filter from a table cell
  or expanded row, a group of an aggregation result, or "Add as column" for
  a nested field now runs the query. Before, these edited the query text and
  left the old results on screen until Run was pressed.
- Choosing "No view" in the Explorer returns the table to the source's
  default columns, widths and newest-first sort. If the query is still the
  view's filter, the filter and the view's time range are cleared too. Before,
  the view's columns, filter and range stayed.
- An alert rule's Groups card shows a loading state until its groups arrive.
  Before, it said "No group is firing." while loading. When the groups or the
  history fail to load, each card now shows the error with a Retry instead of
  reading as empty.
- The sign-in page says "Your session ended. Sign in again." when a browser's
  session has ended, for example because the same user signed in elsewhere
  with the default `auth.max_concurrent_sessions` of 1. This works across tabs
  and browser restarts. On single-sign-on-only instances, the page now waits
  for a click instead of sending the user straight back to the identity
  provider.
- A dashboard says "not found" only when the server answers 404. Other
  failures show "Failed to load" with a Retry, and a load that a newer one
  replaced no longer overwrites what the page shows. Before, a failed or
  abandoned read could show "Dashboard not found or you don't have access."
  for a dashboard that exists.
- Field values on a ClickHouse source answer 400 instead of 500 for a filter
  with an aggregation pipe and no `query_language`, and for a filter that
  names a column the table does not have.

## [2.8.1] - 2026-11-22

Fixes found while recording the v2.8.0 launch videos. No migrations: upgrade
in place from v2.8.0.

### Fixed

- Email delivery works with a display-name SMTP From address such as
  `Logchef <logchef@example.com>`. Before, the whole value went into
  `MAIL FROM`, so strict servers refused every alert, report and test email.
  The From setting now refuses a value that is not an email address.
- The field sidebar shows values after a LogchefQL aggregation such as
  `level=error | count() by service`, counted over the filter in front of
  the pipe. Before, every field failed to load with HTTP 500 on ClickHouse
  and VictoriaLogs sources. A malformed field-value filter is now a 400.
- An expanded Explorer table row keeps its Fields/JSON switch and Show
  Context within the visible width, down to phone width. Before, a long
  column pushed them off screen to the right of the table. The table header
  also stays pinned while the rows scroll.
- Dashboard table panels show time columns in one format and in the
  viewer's zone on every backend. Before, a VictoriaLogs table printed raw
  UTC ISO times and a Loki table printed local times with nanosecond digits.

## [2.8.0] - 2026-11-22

Logchef reads Grafana Loki as a third backend, LogchefQL counts and groups,
and alerts fire per group. Queries are now on the record: the audit log
stores each query run with its full text, and Query Activity shows who uses
Logchef, which sources are slow and which query patterns cost the most.
Scheduled reports, saved Explorer views, shared dashboard editing and a
ClickHouse schema advisor complete the release.

**Back up the metadata database, then stop every old replica before the
first new one starts.** Alerting v2 does not support a rolling upgrade, so
plan for downtime. Startup runs 18 migrations on each store (SQLite 000042
to 000059, Postgres 000016 to 000033). Treat them as forward-only: the alert
migrations move each rule's targets into destinations and cannot be undone,
so rolling back means restoring the backup. Alert API fields, configuration
keys and token scopes also change. Read the [Upgrade notes](#upgrade-notes)
before you upgrade.

### Highlights

- **Grafana Loki.** Point Logchef at a Loki tenant and search it with
  LogchefQL, which compiles to LogQL, or with native LogQL. The histogram,
  field sidebar, live tail, log context, saved queries, dashboards, alerts,
  AI query generation, the CLI and the MCP server all work on Loki. A Loki
  source gives its teams the whole tenant, so link it only to teams you trust
  with all of it.
- **LogchefQL aggregations.** `level=error | count() by service` counts,
  sums, averages and takes percentiles of matching logs, with up to 5 `by`
  keys, one of which can be a time bucket. The same text runs on ClickHouse and
  VictoriaLogs. Explorer shows the result as a table or a chart, and **Add to
  dashboard** turns it into a panel. The CLI, MCP and Ask Chef run
  aggregations too.
- **Alerting v2.** One rule watches every service: with **Group by**
  `service`, each group fires, notifies and resolves on its own. Rules decide
  what an empty result means, silences mute maintenance windows without
  stopping evaluation, and **Run backtest** replays an unsaved rule over up
  to the last 7 days before you save it. Notifications go to reusable email,
  webhook, Slack and PagerDuty destinations through a delivery queue that
  retries failures and records every attempt.
- **Audit log.** Logchef records configuration changes, sign-ins, OAuth
  consent, exports and query runs. Each `query.run` event holds the full
  query text, the time range, the rows returned and scanned, the duration and
  the outcome, whether the query came from the Explorer, a dashboard, the
  CLI, the API, an MCP client, Ask Chef, a live tail or a log context read.
  Global admins browse it in the UI, read it through the API, list it with
  `logchef audit list`, or ship it off the host as JSON log lines.
- **Query Activity, rebuilt.** **Administration → Query Activity** shows
  adoption, the busiest and slowest sources, and the repeated query patterns
  that cost the most. Each number compares with the window before it, with
  latency percentiles, scan cost and failure rates. Click a source or a user
  to scope the whole page to it.
- **Scheduled reports.** Email a dashboard, one dashboard tab or a saved
  query every hour, day, week or month. Each run checks the owner's access,
  and each Logchef recipient's copy locks the panels that recipient cannot
  see. External addresses need a global admin to allow them.
- **Saved Explorer views.** Save a source's columns, sort, display mode and
  optional query defaults as a personal, team or source view, set a default
  per scope, and share links that carry your layout.
- **Shared dashboard editing.** Team owners, admins and editors can edit a
  shared dashboard when they have edit rights on every team its query panels
  use. Only the creator and global admins can delete it.
- **ClickHouse schema advisor.** A global admin presses **Run analysis** on
  Source Inspection. The advisor joins the filter shapes of real Explorer
  queries with the table's metadata and suggests bloom filter and text
  indexes, materialized columns, `LowCardinality`, codecs, and reviews of
  sorting keys, partition keys and retention. Each finding shows its evidence
  and any suggested DDL. Logchef never runs the DDL.
- **MCP and CLI.** MCP clients query Loki, run aggregations, list saved views
  and see alert groups, silences and deliveries. CLI 0.5.0 adds
  `logchef advisor`, `logchef audit list`, `logchef reports`, `logchef views
  list`, `logchef open --view`, LogQL through `logchef sql`, and aggregation
  tables.
- **Source access and secrets.** A team admin can link only sources they
  can access. Provisioning exports reference custom header values by
  environment variable instead of writing them out.

### Added

- Team owners, admins, and editors can edit shared dashboards when they have
  edit rights on every team that the current and proposed query panels use
  and can access their sources. To save using team permissions, keep at least
  one query panel. Only the dashboard creator and global admins can delete a
  dashboard. Dashboard summaries return `can_delete` separately. Reload an
  open Logchef tab after upgrading to get the new edit and delete controls.
- Grafana Loki sources. A global admin adds one in the UI, the API or the
  provisioning TOML with a base URL, an optional tenant (sent as
  `X-Scope-OrgID`), a default stream selector, a parser (none, JSON or
  logfmt) and an optional access principal. The URL, tenant, selector and
  principal are fixed after creation. LogchefQL compiles to LogQL, and the
  new LogQL tab runs native LogQL as written, paged past Loki's 5,000-entry
  limit. The histogram, field sidebar, live tail (polling every 2 seconds),
  per-stream log context on LogchefQL rows, saved queries, dashboards,
  condition and native LogQL alerts, AI query generation, the CLI and the MCP
  server work on Loki. Histogram buckets start on UTC boundaries, and an entry
  exactly on a bucket edge can count differently from the search. Exports,
  windowed search, the source activity chart and LogchefQL aggregations are
  not available. A Loki source gives the teams it is linked to the whole
  tenant: the selector does not restrict native LogQL. The CLI now reads a
  fractional `execution_time_ms` and prints it rounded to whole milliseconds.
  When the field sidebar opens, one request preloads indexed values for up to
  30 stream labels under the query's selector. Preloaded values have no row
  counts. Other fields load on demand. To use MCP `get_log_context` on Loki,
  pass the target row's complete label map as `stream_labels`. Logchef
  verifies the labels against Loki's series index and reads that stream.
  The new Grafana Loki tutorial and LogQL Queries guide cover setup, the
  LogchefQL mapping and every difference.
- LogchefQL aggregations. A pipe after the filter counts and summarizes the
  matching logs: `level=error | count() by service`. The functions are
  `count`, `count_distinct`, `sum`, `avg`, `min`, `max` and the approximate
  percentiles `p50`, `p75`, `p90`, `p95` and `p99`,
  with up to 5 `by` keys, a `time` or `time(5m)` bucket, and optional
  `| sort` and `| limit` stages. The same text runs on ClickHouse and
  VictoriaLogs. Explorer and dashboard result panels can show the results.
  **Add to dashboard** opens the panel builder on an editable dashboard with
  a new result panel prefilled from the query and current view. The CLI
  prints direct aggregations and aggregations run from saved queries or
  collections as tables. Use `--interval` with `logchef query` for a bare
  `time` key. MCP `query_logchefql` returns aggregation results. Ask Chef can
  cite aggregation results and preserve the bucket interval when you reopen
  a citation. Live tail,
  the histogram and other features that need log rows refuse an aggregation.
  On ClickHouse an aggregation is bounded to 100,000 groups and
  `query.aggregation_max_memory_bytes` (default 2 GiB). The new Aggregations
  docs page covers the syntax, limits and backend differences.
- Alert rules can group by result columns in native mode. A ClickHouse query
  with `GROUP BY service`, a LogsQL `stats by (service)`, or a LogQL metric
  query with `sum by (service)` can fire and resolve each service on its own.
  Set **Group by** to `service` to get one notification per group with the
  group values in the labels. The alert page lists the
  groups and resolves one at a time; the alert list shows "N firing".
  Changing **Group by** closes the open episodes and sends each announced
  group's resolved notification, so its PagerDuty incident closes. A
  grouped result with a repeated group, a missing group column or more than
  100 rows is an evaluation error, never a partial update.
- ClickHouse alert queries accept the dashboard time macros `{{__from}}`,
  `{{__to}}` and `{{__time_filter}}`, which expand to the rule's lookback
  window ending at the evaluation instant. The SQL templates now use
  `{{__time_filter}}`. Save-time validation and evaluation render the macros
  the same way. A query without macros runs unchanged.
- Alert conditions are LogchefQL rules compiled on the server. The condition
  editor stores one aggregation, such as
  `status >= 500 | count() as value by service`, with `query_language`
  `logchefql`, and the server compiles it at every evaluation, so the test,
  the backtest and the scheduled run read the same query. **Group by** works
  in condition mode on ClickHouse and VictoriaLogs, with up to four keys that
  fill `group_by`. A Loki condition takes one ungrouped `count`, `sum`, `avg`,
  `min` or `max`. A condition with no aggregation, a `time` key, more than one
  aggregate or more than four keys answers 400. An aggregate with no numeric
  input in the window counts as no data and follows the no-data policy. The
  form no longer previews the compiled query.
- Alert rules decide what an empty result means. **When the query returns no
  rows** is `zero` (compare 0 with the threshold, the default and the old
  behavior), `no_data` (open a no-data episode and notify once) or `keep`
  (keep the state). Under `no_data` and `keep` a named group that returns no
  row for 24 hours is forgotten and its episode resolves; an ungrouped rule's
  `no_data` episode stays open until rows return. A rule tracks at most 200
  groups. **Notify when resolved** (`notify_on_resolve`, default on) turns the
  resolved notification off per rule.
- Silences mute notifications without stopping evaluation. A silence covers a
  source, one rule or all of the source's rules, and up to five label
  matchers. It runs once for up to 30 days, or every week on chosen days for
  up to 24 hours in an IANA time zone, for maintenance windows. A silenced
  group still changes state and writes history, and sends nothing: a
  notification queued before the silence, or its retry, waits until the
  silence ends. The notification it owes goes out when the silence ends, and
  a group that fired and resolved inside a silence sends nothing. Anyone who
  sees the source and holds `alerts:write` can create one; the creator and
  global admins edit and delete it. The
  **Silences** tab lists them, and **Silence** on a group of a rule starts one
  for an hour. Routes: `/api/v1/alert-silences`.
- Backtest. **Run backtest** in the alert form replays an unsaved rule over
  the last hour, 6 hours, 24 hours or 7 days, at up to 120 instants, through
  the same grouping, no-data and threshold rules as live evaluation, and shows
  the episodes, the notifications it would have sent and a state strip. It
  writes nothing. A ClickHouse query must read its window from the time macros
  (422 otherwise); VictoriaLogs and Loki queries always replay. One backtest
  per user and two in total run at once (429 otherwise), each for at most 60
  seconds. Route: `POST /api/v1/alerts/backtest`.
- Notification destinations. Alert targets are reusable email, webhook, Slack
  and PagerDuty destinations, private to their creator, shared with a team or
  global, managed on the **Destinations** tab and picked in the alert form. A
  destination's URL or routing key is never returned by the API, written to an
  audit event or logged. Only global admins can add an email address outside
  Logchef. Routes: `/api/v1/notification-destinations`, with the new token
  scopes `destinations:read` and `destinations:write`.
  - Slack destinations post Block Kit messages to an incoming webhook on
    `hooks.slack.com` or `hooks.slack-gov.com`.
  - PagerDuty destinations send Events API v2 events with one `dedup_key` per
    group, so a resolve closes the incident its trigger opened.
  - Webhook payload version 2 has the event, the rule, and the group in
    `instances`. New webhook destinations default to it. Version 1 is the 2.7
    payload byte for byte.
- Alert notifications go through a delivery queue. The evaluation writes
  delivery rows with the rule's state, and a drain sends them every 10
  seconds with retries after 30 seconds, 2, 10 and 30 minutes, honoring
  `Retry-After` up to 10 minutes, and fails after five attempts. Email is sent
  at most once, and an email whose outcome is unknown is marked `unknown`.
  Webhook requests carry the header `Logchef-Delivery-Id`. Each history entry
  lists its deliveries with their state and last error. Messages over 256 KiB
  are recorded as failed without a send attempt.
- Metrics for the job runner (`logchef_jobs_runs_total`,
  `logchef_jobs_run_duration_seconds`, `logchef_jobs_schedule_lag_seconds`),
  notification deliveries (`logchef_notification_deliveries_total`,
  `logchef_notification_deliveries_pending`) and
  backtests (`logchef_alert_backtests_total`). The Alerting docs page is
  rewritten for all of the above.
- Saved Explorer views. A view holds a source's visible columns with their
  order and widths, the sort, the display mode, and optionally a LogchefQL
  filter and a relative time range that fill an empty editor and an unset
  window. A view is personal, shared with a team, or shared with every team
  that has the source, and each scope can set a default view. The picker in
  the results toolbar saves, picks, updates and resets views; Manage views
  renames, duplicates, deletes and sets defaults, and removes columns a source
  no longer has. The Explorer URL names the active view as `view=<id>`, and a
  share link carries a copy of the sender's layout. `logchef open --view` and
  `logchef views list` use views from the CLI, and the MCP tool
  `list_saved_views` lists them. Declare managed source views in provisioning
  TOML with `[[sources.views]]`. The UI and API treat those views as read-only.
  The new Saved Views docs page covers it.
- Audit log. Logchef records configuration changes, sign-ins (including
  failed ones), OAuth consent and grant revocations, and log exports as audit
  events, plus query runs, each with the actor, how they authenticated, the
  target and the fields that changed. Credentials are recorded only as
  "changed", and stored query text (saved queries, alerts, shares, views) only
  as a digest. Every data query on `/logs/query`, `/logs/windowed` and
  `/logchefql/query` records one `query.run` event with the full query text,
  the requested time range and limit, the rows returned and scanned, and the
  duration, success or failure; it is written in the background, so queries
  do not wait for it. An export records its full query and time range on
  `log_export.create`, its rows and bytes on the new `log_export.complete`,
  and each download on `log_export.download`. The Audit Log page names sources
  and teams, and shows query text and result stats on query and export
  events. Provisioning runs, startup admins, OIDC
  auto-provisioning and the report scheduler record their changes too. Global
  admins browse and download events in Administration → Audit Log, and read
  them through `GET /api/v1/admin/audit-events` and its NDJSON `/export` with
  a session or an API token that has the new `audit:read` scope. Use that API
  token with `logchef audit list` to filter events from the CLI. By default,
  Logchef also writes each event as a JSON log line with `msg` `audit` for
  shipping off the host.
  API token creation and log exports fail closed: if the event cannot be
  stored, the request answers 503 and no token or data leaves the server. The
  new Audit Log docs page covers the event format, every action, retention and
  the metrics.
- `query.run` audit events for reads outside the query endpoints. Each MCP or
  Ask Chef tool call that reads logs records one event with `detail.mode`
  `mcp` or `ask_chef` and `detail.tool`, as the user it ran for: an MCP call
  carries the OAuth grant and client, and an Ask Chef call carries the session
  or API token of the turn request. A live tail records one event with mode
  `tail` when the session ends, with its filter, the rows it sent and how long
  it ran. A log context request records one with mode `context`, its anchor
  and the rows returned. A failed read records a failure with the same reason
  codes as other queries. None of these write query history.
- ClickHouse schema advisor. Logchef records the filter shape of each
  Explorer query on a ClickHouse source (columns, Map keys, JSON paths and
  match kinds, never values) and joins it with the table's metadata. A global
  admin presses **Run analysis** on Source Inspection and gets findings, each
  with evidence, expected benefits and costs. Suggested DDL covers bloom
  filter indexes, text indexes (ClickHouse 26.8 or later), materialized
  columns for frequently queried Map keys or JSON paths, `LowCardinality`,
  and codecs. The advisor also suggests reviews of sorting keys, partition
  keys and retention. Logchef never runs the DDL.
  Every ClickHouse read has a budget, and the report shows what each read.
  Findings can be dismissed and restored, with audit events. If the advisor
  can read `system.query_log`, each finding shows the last seven days of table
  reads by all clients on the ClickHouse server that answered. A per-source
  **Refresh weekly** switch, off by default, runs the analysis every Monday
  at 03:00 UTC on the job runner. The report is
  also served at `GET /api/v1/admin/sources/:id/advisor` and its `/refresh`,
  and printed by `logchef advisor <source>` with `--refresh`, `--ddl` and
  `--output json`. The new Schema Advisor docs page covers the rules,
  thresholds, budgets and metrics.
- Scheduled reports. A report emails a dashboard, one dashboard tab or a saved
  query on an hourly, daily, weekly or monthly schedule in its own timezone,
  to its owner, chosen users and teams, and, when a global admin allows them,
  email addresses outside Logchef. The email is HTML with a text copy:
  stat panels become tiles, tables become tables, and charts, toplists and
  pies become bar tables of at most 24 bars and 5 series. A saved query can
  attach its rows as a CSV file. A report runs with its owner's access,
  checked at every run, and each user's copy locks the panels that user
  cannot see in the UI; an external address gets the owner's view. Two
  settings, off by default and changed only by a global admin from a browser
  session, gate external addresses: `reports.external_recipients` and
  `reports.allowed_email_domains` (`*` for every domain). Reports pause when
  the owner is deactivated or after three failed runs, and a report with no owner can be claimed. The
  Reports page lists your reports with their next and last run, the reports
  sent to you, and every report for global admins; it has an editor with a
  preview and a test send, and a run history. **Schedule report** opens the
  editor from a dashboard or a saved query. Deleting either also deletes its
  reports. The dashboard delete dialog shows the number of affected reports.
  `logchef reports list`, `runs` and `run` list reports, read the history and
  send one now. The routes live under `/api/v1/reports` with the new
  `reports:read` and `reports:write`
  token scopes, and four `logchef_report_*` metrics count runs, panels and
  deliveries. The new Scheduled Reports docs page covers it.

### Changed

- Explorer table header filters now add conditions to the LogchefQL query and
  rerun it against the source. The loaded-rows search still searches the
  current results.
- Alert rules run on the background job runner. Each rule is a job at its own
  frequency, and one replica evaluates each tick, so several replicas on
  Postgres no longer each evaluate every rule. The window ends at the tick's
  due time. After downtime, each rule evaluates once, at its latest due tick.
  New and edited rules need a frequency of at least 10 seconds.
- A grouped rule sends one notification per group to every destination type,
  including email, Slack and webhook version 2.
- **Administration → Query Activity** answers who uses Logchef, which
  sources are hot or slow, and which repeated query patterns cost the most.
  It counts human users by default, with a switch to service accounts or
  all, and names service accounts by their full name. Clicking a source or
  a user scopes the whole page. Every number compares with the window of
  the same length before it, with latency percentiles, scan cost and
  failure rates. Sources show open schema advisor findings, and filter
  shapes link to the advisor finding on one of their columns.
  `GET /api/v1/admin/query-stats` takes `account`, `source_id` and
  `user_id` and returns the new payload; its old fields are gone.
- MCP `list_alerts`, `get_alert_history` and the `investigate_alert` prompt
  describe groups, no-data episodes, silences and deliveries.

### Removed

- `GET /api/v1/admin/query-activity` and the recent query sample and slowest
  recent queries on Query Activity.
- `alerts.evaluation_interval`. Each rule runs at its own frequency.
- `recipient_user_ids` and `webhook_urls` in alert requests and responses.
  Use `destination_ids`.
- `POST /api/v1/admin/settings/test-webhook` and the webhook test dialog in
  Administration. Use `POST /api/v1/notification-destinations/test` or **Send
  test** on a destination.

### Fixed

- Live tail releases its slot as soon as the client disconnects, on every
  backend. Before, a closed tail held its slot until its 15-second heartbeat
  failed to write.
- A dashboard of 4 or more panels with a cache TTL of 0, or with the server
  cache off, no longer rejects one of its own panels with "Too many active
  preview queries". Panels now always run as dashboard queries.
- Dashboard charts: series named `1xx` to `5xx` take gray, green, blue, amber
  and red by meaning; unstacked area charts leave gaps for missing points
  instead of dropping to zero; a one-series bar chart puts its value labels
  above the bars; value-axis labels add decimals until they differ, so
  1500 ms and 2000 ms no longer both read "2 s"; and a negative value with a
  prefix reads -₹0.69 Cr instead of ₹-0.69 Cr.
- The time range button names calendar ranges, so a dashboard that opens on
  `today-6d` shows "Last 7 calendar days" instead of two timestamps.
- MCP `translate_logchefql` and `query_logchefql` default an empty timezone
  to UTC, as documented. Before, `translate_logchefql` on ClickHouse returned
  no `full_sql` without a timezone.
- If a saved view changed since you loaded it, the picker can reload the
  latest version or save your edits as a new view.
- Provisioning export keeps the variable a header was declared with in
  `header_secret_refs`, instead of always writing the generated
  `LOGCHEF_SOURCE_<SOURCE>_HEADER_<HEADER>`. A reference to the generated
  name is not stored, so importing an export still changes nothing.
- When two secrets would export as one environment variable, the export
  answers 409 with a message that names both, instead of a bare 500.
- Creating the local admin from `[auth.local]` at startup records a
  `user.create` audit event by the system actor, label `auth.local`.
- Provisioning on Postgres no longer rewrites every managed source on each
  startup. Postgres stores the connection as JSONB, whose text never matched
  the declared connection, so each run updated every source and recorded a
  source update audit event even when nothing changed.
- The alert test route warned about a missing time filter on every LogsQL and
  LogQL query, whose window Logchef always applies, and missed ClickHouse SQL
  with a `WHERE` but no time condition. It now warns only on ClickHouse SQL
  that uses no time macro and names no timestamp column in `WHERE` or
  `PREWHERE`.
- A read-only demo (`[demo] read_only = true`) allows the alert **Test
  query** and **Run backtest**, Ask Chef and windowed search, which read logs
  and write nothing. Before, each failed with "This public demo is
  read-only". The report editor opens read-only there, since Save, Preview
  and Send test each write or send.
- A saved view's column list applies to log rows only. Before, a view that
  named a group key, such as `app`, hid every other column of an aggregation
  or metric result: a LogQL `sum by (app) (count_over_time(...))` showed only
  `app`, without `time` and `value`. ClickHouse `GROUP BY`, LogsQL `stats`
  and LogchefQL aggregation results now show all their columns.
- A native alert rule with **Group by** set asks for one row per group with
  the Group by columns and a numeric value, instead of a single numeric
  value.

### Security

- Linking a source to a team now requires access to that source. A team admin
  who was not a global admin could link any source in the instance to their
  team and then query its logs. Such a link is now refused as source not
  found. Global admins and provisioning are unaffected.
- Provisioning export no longer writes custom header values of VictoriaLogs
  and Loki sources. A header often carries a credential, such as an API key
  for a fronting proxy, and the export ends up in files people commit or
  share. Each header is now exported as a `header_secret_refs` entry naming
  the environment variable `LOGCHEF_SOURCE_<SOURCE>_HEADER_<HEADER>`, the
  same way `secret_ref` replaces the password or token. Provisioning reads
  `header_secret_refs` on VictoriaLogs and Loki sources, and refuses to start
  when a referenced variable is empty or not set, naming the source and the
  header, instead of saving an empty header. Plain header values in
  `connection.headers` keep working. To apply an export, set each named
  variable to the header's value.
- A failed webhook delivery no longer writes the receiver's response body to
  the server log. A receiver that echoed the request URL put the URL's token
  in the log. The log line names the destination and the HTTP status only.

### Upgrade notes

- The `sources` table gains a nullable `header_secret_refs` column (SQLite
  migration 000058, Postgres 000032). It adds a column and rebuilds no table.
- The `sources` table accepts the new source type `loki` (SQLite migration
  000047, Postgres 000021). Back up the metadata database first: the SQLite
  migration rebuilds `sources` and keeps every row, link and ID. Rolling back
  needs every Loki source deleted first.
- Saved Explorer views add the `saved_views` table (SQLite 000044,
  Postgres 000018).
- Scheduled reports add the `reports`, `report_recipients` and `report_runs`
  tables (SQLite migrations 000046 and 000056, Postgres 000020 and 000030), a
  `reports` settings category with the two external-recipient settings
  (SQLite 000057, which rebuilds `system_settings`; Postgres 000031), and
  a `[reports]` config section: `enabled` (default `true`), `query_budget`
  (default `5m`; the server refuses to start outside 1 to 30 minutes),
  `max_concurrent_runs` (default `2`) and `max_attachment_bytes` (default
  5 MiB). Enable both `jobs.enabled` and `reports.enabled` on at least one
  replica. While alerting is enabled, configure SMTP in **Administration →
  System Settings → Alerts**. Reports continue to send if you then disable
  alerting. A token issued with
  the Read-only preset before this release lacks `reports:read`; reissue it to
  read reports. OAuth sign-ins, including `logchef auth`, cannot reach
  reports: use an API token.
- A new `[audit]` config section bounds the `audit_events` table (SQLite
  000045, Postgres 000019):
  `retention_days` (default 30) and `max_rows` (default 1,000,000), pruned
  every five minutes, 5,000 rows at a time. Every query adds a `query.run`
  event that counts toward `max_rows`, so size it for your query volume, or
  ship the `audit` log line for longer retention. A build of this release line
  from before query events kept 365 days by default: its events older than 30
  days are pruned on the first start unless `audit.retention_days` is set.
  `log_events` (default `true`)
  writes each event as an `audit` log line; set it to `false` to turn the line
  off. The new token scope `audit:read` is in no preset and is not an OAuth
  scope: reading the audit log needs a global admin's session or API token.
- Two token scopes are new, `saved_views:read` and `saved_views:write`. A token
  issued with an explicit scope list before this release, including one made
  with the Read-only preset, gets 403 on the saved view routes until it is
  reissued with the scope. Full access tokens are unaffected. A CLI sign-in
  made before this release lacks `saved_views:read`: run `logchef auth` again.
  An MCP client signed in before this release does not see `list_saved_views`
  until it signs in again.
- The schema advisor adds three tables: `query_shape_stats_daily`,
  `schema_advisor_reports` and `schema_advisor_dismissals` (SQLite migrations
  000049, 000051 and 000053, Postgres 000023, 000025 and 000027). Each creates
  a new table and rebuilds none. Shape rows older than 90 days are pruned once
  a day.
- Query Activity's latency, scan and failure numbers add columns to
  `query_stats_daily` and `query_shape_stats_daily` and a new
  `query_failure_stats_daily` table (SQLite migration 000059, Postgres
  000033). Nothing is rebuilt. Days before the upgrade count queries only, so
  latency percentiles, scan cost and failure rates start on the upgrade day,
  and the page says so.
- Scripts that read `GET /api/v1/admin/query-stats` must move to its new
  payload: the old fields are gone. `GET /api/v1/admin/query-activity` is
  removed.
- **Alerting v2: back up the metadata database, then stop every old replica
  before the first new one starts.** A rolling upgrade is not supported. The
  migrations rebuild the SQLite `alerts` and `alert_history` tables and drop
  the targets that rules held, and an old binary writes columns that no longer
  exist and evaluates without the new state. The down migrations do not put
  the targets back: rolling back means restoring the backup. The alert
  migrations are:

  | Change | SQLite | Postgres |
  |---|---|---|
  | `jobs` table for the job runner | 000042 | 000016 |
  | `alert_instances`, group columns, `no_data` states; rebuilds `alerts` and `alert_history` on SQLite | 000043 | 000017 |
  | One `alert.evaluate` job per rule; deletes the stored `alerts.evaluation_interval` setting | 000048 | 000022 |
  | `notification_destinations` and `alert_destinations`; moves each rule's targets; drops `recipient_user_ids_json` and `webhook_urls_json` | 000050 | 000024 |
  | `alerts.notify_on_resolve` | 000052 | 000026 |
  | `alert_silences` | 000054 | 000028 |
  | `notification_deliveries`; removes the `delivery_*` keys from open history entries | 000055 | 000029 |

- Existing rules keep their behavior: each is an ungrouped rule with the
  `zero` no-data policy and resolved notifications on. A firing rule keeps its
  open episode and sends no second firing message after the upgrade, and its
  resolved message still goes out. A delivery retry that was pending or
  interrupted at upgrade time is dropped. When a rule has more than one open
  history entry, the newest stays open and the older ones close as
  "superseded at upgrade". History entries from before the upgrade show no
  delivery detail.
- Each rule's targets become destinations. Every distinct webhook URL of one
  creator becomes one private webhook destination of that creator, named
  `Webhook <host>`, on **payload version 1**, which preserves the payload
  format for deliveries that are sent. Each rule with recipients gets a
  private `Email for <rule name>` destination with the same users. A rule without a creator gets
  destinations without a creator, which only global admins can edit. Move a
  receiver to version 2 in the destination form when it is ready. Webhook
  requests now carry `Logchef-Delivery-Id`, and delivery is at least once, so
  a receiver that must not act twice should drop a repeated id.
- **Breaking for scripts:** an alert create or update that contains
  `recipient_user_ids` or `webhook_urls`, even as an empty array, answers 400.
  Create a destination with `POST /api/v1/notification-destinations` and pass
  its id in `destination_ids`. Alert responses no longer carry the two
  fields. A `frequency_seconds` below 10 answers 400 on create and update; an
  existing rule below 10 seconds keeps its stored value and runs every 10
  seconds. `POST /api/v1/admin/settings/test-webhook` is removed: use
  `POST /api/v1/notification-destinations/test` with a saved destination
  `id` or an unsaved webhook destination definition. An API token needs
  `destinations:write`. Check `data.ok` and `data.results`. An HTTP 200 can
  include a failed delivery.
- Condition rules saved before this release keep the native query the form
  generated and run it unchanged. Saving one from the form stores it as a
  LogchefQL rule. No migration changes them.
- Two token scopes are new, `destinations:read` and `destinations:write`. A
  token issued with an explicit scope list before this release, including the
  Read-only and Alerts manager presets, gets 403 on the destination routes
  until it is reissued with the scope.
- Config: remove `alerts.evaluation_interval` (and
  `LOGCHEF_ALERTS__EVALUATION_INTERVAL`). Logchef ignores it, and the
  migration deletes its stored setting. New: `[jobs] enabled` (default
  `true`), `[jobs] poll_interval` (default `2s`) and
  `[alerts] max_concurrent_evaluations` (default `4`). At least one replica
  needs both `jobs.enabled = true` and `alerts.enabled = true` to evaluate
  rules and deliver notifications. Replicas with both enabled share the jobs.
  At startup, a stored `alerts.enabled` setting takes precedence over the
  configuration file and environment. If you send email, verify SMTP in
  **Administration → System Settings → Alerts**.
- Retryable webhook, Slack, and PagerDuty failures retry after 30 seconds,
  2 minutes, 10 minutes, and 30 minutes, up to five attempts. Permanent
  failures end immediately. The queue marks messages over 256 KiB as
  failed before sending.

## [2.7.0] - 2026-11-15

Dashboards grow up. Panels run SQL as written and show the result as stats
with comparisons and sparklines, bar, line, area and pie charts, toplists, or
tables with rules and formats, across tabs and free grid sizes. Built-in time
macros let one query follow any time range. A query's own `LIMIT` is respected
everywhere, and results that ClickHouse could have cut say so. Saves are
atomic, collection links no longer grant edit by accident, and the Explorer is
easier to read. Startup runs three database migrations on each metadata store
(SQLite 000039, 000040 and 000041, Postgres 000013, 000014 and 000015): back up
the metadata database first, and read the upgrade notes.

### Upgrade notes

- **Breaking for scripts:** CLI variables are now typed and rendered by the server.
  Pre-quoted values such as `--var "d='2026-11-12'"` must drop their quotes,
  for example `--var d=2026-11-12`.
- After upgrading, reload any Logchef tab that was already open. Save dashboard
  edits before the upgrade: an old tab's save is refused with 428 and its draft
  cannot be saved.
- **Breaking:** dashboard updates now require the `revision` returned by GET,
  create, or the previous successful save. Scripts must send that integer in
  each PUT body. A PUT without it returns 428. A stale revision returns 409
  without changing the dashboard. The server ignores `updated_at` in PUT bodies.
- Startup migrations add the revision counter to existing dashboards, starting
  at 1, on both SQLite and Postgres.
- With several replicas on Postgres, a rolling deploy can show the reload banner
  twice: a reload during the rollout can reach a replica still on the old
  version. Reload again once the deploy finishes.
- Back up the metadata database. The migration adds `kind` to
  `collection_items` and sets it for every existing link. A link keeps
  delegation (`managed`) only when a shared collection holds it and the user
  who added it is the query's creator or a global admin at upgrade time. Every
  other link, including one whose adder was deleted, becomes a `pin`, and the
  owners and editors of that collection lose edit on that query until the link
  is converted. To list the links that will lose delegation before upgrading,
  run this read-only query on SQLite (on Postgres compare `is_personal` with
  `false`):

  ```sql
  SELECT ci.collection_id, ci.saved_query_id, ci.added_by, ci.created_at
  FROM collection_items ci
  JOIN collections c ON c.id = ci.collection_id
  WHERE c.is_personal = 0
    AND NOT EXISTS (SELECT 1 FROM saved_queries q
                    WHERE q.id = ci.saved_query_id AND q.created_by = ci.added_by)
    AND NOT EXISTS (SELECT 1 FROM users u
                    WHERE u.id = ci.added_by AND u.role = 'admin');
  ```

  After the upgrade, global admins see the same links under **Library → All
  queries → Links that lost delegation** and can convert each one. The report
  is also at `GET /api/v1/admin/collection-links/report`.
- `POST /api/v1/collections/:id/items` now answers with the link
  (`collection_id`, `saved_query_id`, `kind`, `added_by`, `sort_order`,
  `created_at`) instead of `{"message": "Item added"}`. It returns 201 for a
  new link, 200 for a repeated request of the same kind, and 409 when a link
  of the other kind exists. It never changes an existing link.
- On the item routes, a caller who takes no part in the collection now gets
  403 instead of 404, and a request from a user without access to the query's
  source gets 403 instead of 400. `DELETE` of a link that does not exist now
  answers 404 instead of 200.
- **Breaking for scripts:** a dashboard saved by this version's frontend is
  stored as panel schema 2. A client reads it only when it sends
  `X-Logchef-Dashboard-Schema: 2`; without that header, or with `1`, GET
  returns an empty schema 1 blob with `panels_corrupt: true`, `min_schema: 2`
  and `can_edit: false`. A client writes it only when it also sends
  `X-Logchef-Dashboard-Features` with the comma-separated features its code
  supports (`result_frames`, `formats`, `result_charts`, `stat_compare`,
  `thresholds`, `table_rules`, `column_formats`, `tabs`, `free_grid` and `panel_time` in this
  version); a save that would drop a stored feature, or a schema 1 body on a
  schema 2 dashboard, returns 409. Any other schema header value returns 400.
  Dashboards that no schema 2 client has saved stay schema 1 and keep working
  for scripts as before.
- `GET /dashboards` returns summaries (`panel_count`, `panel_types`,
  `tab_count`, `corrupt`, `can_edit`, `revision`) and no panel blobs. A script
  that read blobs from the list must read each dashboard with
  `GET /dashboards/:id`. A client without the schema header still sees
  `panels` and `panels_corrupt: true` on every summary.
- A schema 2 save drops keys the server does not know. A script that stored
  its own keys in a panel blob loses them the first time the new frontend
  saves that dashboard.
- Dashboard names are limited to 200 characters and descriptions to 2,000,
  counted in Unicode code points. Longer names from before this version are
  cut in the list and returned whole by `GET /dashboards/:id`.
- Startup fills derived list columns for every existing dashboard on both
  SQLite (migration 000041) and Postgres (000015). The step is idempotent and
  reads each blob once.
- **Breaking for alerts:** a ClickHouse alert saved before this version whose
  query `SETTINGS` can stop ClickHouse early without an error records an
  evaluation error on every run after the upgrade, instead of comparing a
  value that may be partial. Such `SETTINGS` set an overflow mode such as
  `read_overflow_mode` or `read_overflow_mode_leaf` to anything but
  `'throw'`, set `limit`, `offset` or `skip_unavailable_shards` to anything
  but 0, or set `max_result_rows` or `max_result_bytes` without
  `result_overflow_mode = 'throw'`, with the name quoted or not. To fix such
  an alert, edit its query: set each overflow mode to `'throw'`, remove the
  other settings, and save. The save checks the query again.
- ClickHouse queries now fail when a shard does not answer, even when the
  ClickHouse user's settings profile sets `skip_unavailable_shards`. Before,
  the other shards' rows came back as a complete result.
- **Breaking for scripts:** a request variable cannot use the name of a
  built-in macro (`__from`, `__to`, `__time_filter`, `__interval`,
  `__interval_s`, `__timezone`, `__tz_offset`). Such a request returns 400. A
  new saved-query variable cannot start with `__`. A saved query that already
  has such a variable keeps working, unless the name is one of the macros.
- `timezone` is validated on every query endpoint: `logs/query`,
  `logs/histogram`, `logchefql/query`, `logchefql/translate`, the field value
  endpoints and exports. A name that is not an IANA zone returns 400, where
  raw queries forwarded it unchecked before.
- A dashboard with a fixed panel interval, a panel range or a calendar default
  range uses the `panel_time` feature. A script must declare `panel_time` in
  `X-Logchef-Dashboard-Features` to save such a dashboard.

### Security

- Collection links have a kind. A `pin` is a bookmark and grants nothing. A
  `managed` link delegates edit on the saved query to the collection's owners
  and editors. Only the query's creator or a global admin creates, converts or
  removes a managed link; any participant pins and unpins. Before this change
  any participant could create a shared collection, pin a query they could
  only view, and edit it.
- A source edit asks for stored secrets again when the endpoint or transport
  changes. A ClickHouse password is reused only for the same host, username
  and TLS setting, and VictoriaLogs credentials only for the same base URL.
  Before, an edit could send a stored secret to a new server, or over
  plaintext after TLS was turned off, including through a direct API call.

### Added

- Result charts: a panel maps result columns to roles and draws bars, lines,
  areas, pies and toplists from them, with category or time scales, stacking,
  value labels and legends. Value labels sit above grouped bars and inside
  stacked segments. Suggested roles come from a preview, and a guessed column
  kind stays unconfirmed until the author picks it.
- Stat panels can compare the selected row with the previous one, colour the
  change as good or bad, and draw a sparkline of the series. Deltas and
  percentages use exact arithmetic.
- ClickHouse sources backed by an ordinary view can opt in to Recent activity
  (`connection.activity.allow_view`). The query runs through the view with a
  3-second limit and row and byte caps (50 million rows and 1 GiB by default),
  and fails with "source activity limit exceeded" instead of returning partial
  counts. View sources no longer show zero storage totals.
- Dashboard thresholds color stat values or backgrounds and draw chart reference
  lines. Tables support cell and row rules, visible columns, and number and time
  formats. Thresholds and numeric rules compare exact values.
- Query variables now support `day`, labelled "Date", with a date-only picker
  and `YYYY-MM-DD` literals in SQL, LogsQL, and LogchefQL. The existing `date`
  type is labelled "Date and time" and keeps its output unchanged.
- Dashboards can have up to 10 tabs. Each tab has its own grid, the open tab
  is in the URL as `tab=<id>`, and a tab runs its queries when it is first
  shown. A refresh, a time range change and auto-refresh run only the open
  tab. In edit mode you can add, rename, reorder and delete tabs and move a
  panel to another tab. A dashboard with more than one tab stores the `tabs`
  feature.
- A dashboard panel can be any width from 2 to 12 columns and up to 12 rows
  tall (was seven preset widths and 6 rows). A dashboard that uses such a size
  stores the `free_grid` feature. An older client cannot save over a
  dashboard with tabs or free sizes and asks you to reload before editing.
- Built-in time macros in ClickHouse SQL and LogsQL: `{{__time_filter}}`,
  `{{__from}}`, `{{__to}}`, `{{__interval}}`, `{{__interval_s}}`,
  `{{__timezone}}` and `{{__tz_offset}}`. The server renders them from the
  request's `start_time`, `end_time`, `timezone` and the new `interval`
  field, so one query follows any time range. They work in the Explorer's
  SQL mode, in dashboard panels, in exports, from the CLI and from MCP. A
  macro whose input is missing returns 400.
- A dashboard panel can set its own bucket size (`query.interval`): auto, or a
  fixed window from `1s` to `24h`. A count panel can show 24-hour buckets on a
  7-day range. A fixed size that would give more than 1,000 buckets is raised
  and the panel shows the size it used.
- A dashboard panel can pin its own time range (`query.range`), rolling or
  calendar, in place of the dashboard range.
- The calendar range `today-<n>d`, for a panel range and for a dashboard's
  default range. `today-6d` runs from the start of the day six days ago until
  now, in the viewer's timezone.
- Panels show chips: **Fixed window** for ClickHouse SQL that sets its own
  window and ignores the time picker, the panel's own range, and its bucket
  size. A VictoriaLogs count panel names a daylight-saving change inside its
  range, because its buckets keep the offset of the range start.
- `logchef sql` gains `--interval` and a repeatable `--var NAME=VALUE`, and
  sends the time window with a query that uses a time macro. The MCP tool
  `query_logs` gains `timezone`, `interval` and `variables`, and
  `get_log_histogram` gains `variables`.
- Dashboard stats can run SQL aggregates and LogsQL stats queries as written,
  reduce a value column, and show the selected row's date. The builder offers
  ClickHouse SQL, confirmed column kinds, and number formats with decimal
  scaling, notation, units, prefix, and suffix.
- Dashboard frames preserve wide integers and decimals through stats and
  tables. Invalid typed cells become NULL with a notice. Date-only values
  keep their calendar date across timezones. Visual edits reuse the frame.
- A banner asks you to reload when the server version differs from the version
  that served the page. The check runs on load and on window focus, at most
  every 30 seconds. The banner itself never reloads the page. Its Reload button
  asks first when a dashboard has unsaved edits.
- When someone else saved a dashboard while you were editing it, Save opens a
  dialog with three choices: save your version as a copy, overwrite theirs after
  seeing when it was saved, or discard yours and load theirs.
- `PUT /api/v1/collections/:id/items/:queryID` with `{"kind": "pin" |
  "managed"}` converts a link. A global admin needs no part in the collection,
  so a link whose creator's account is gone can still be converted. Every
  conversion writes a log line.
- `GET /api/v1/admin/collection-links/report` lists the pins in shared
  collections with the owners and editors a conversion would delegate to.
- The save dialog and the collection view show **Collection editors can edit**
  when the query's creator or an admin adds a query to a shared collection, on
  by default. The collection view shows each link's kind and lets the creator
  or an admin switch it.
- Right-click a cell to copy it or filter on it. Long values, such as a
  message, get a contains filter (`msg~"..."`) instead of an exact match on
  the whole line.
- The expanded row lists every field, nested JSON keys included, with
  filter, exclude and "Add as column" actions. Nested keys use the existing
  dotted syntax, for example `msg.http.status`.
- A Wrap toggle shows long values on several lines.
- Compact view: timestamps show milliseconds, and one optional prefix field
  (for example `job_name`) shows before each line. The choice is kept per
  source.
- "Add to query" next to the loaded-rows search turns the term into a
  contains filter on the message field.
- Panel blobs may be up to 512 KiB (was 100 KB).
- The server upgrades every stored schema 1 dashboard to schema 2 when a schema
  2 client reads it, without rewriting the stored blob. Existing dashboards
  look the same and send the same panel requests.
- A dashboard whose stored panels fail validation opens with a notice instead
  of an error. Its creator or an admin gets the stored blob back as
  `raw_panels_json` from `GET /dashboards/:id` for repair; other users get 403.

### Changed

- Every link, member and team-share write runs in one transaction under the
  collection's lock. A write the database cannot serialize answers 503 with
  `Retry-After: 1`; nothing is written and the client retries.
- The message column takes the width left over by the other columns.
- The rows the query scanned move to the stats strip as "N scanned". The
  table and compact views show "Showing 1–50 of 100 rows", like the JSON
  view.
- LogchefQL syntax errors read as plain sentences, such as "expected a value
  after `msg~`", in the UI, the API and the CLI.
- While an error is shown, the previous results are dimmed and marked as
  coming from the previous run.
- High-cardinality fields in the Fields panel say there are too many
  distinct values instead of listing fragments. Every field shows its type
  badge, collapsed or expanded.
- The query toolbar's AI Assistant is now "Generate SQL" and appears only in
  SQL mode. Ask Chef is the assistant for Search mode.
- The filter editor starts at one line and grows with its content. The
  histogram hint moved into a tooltip.
- The search box beside pagination is labelled "Search loaded rows", since
  it only filters rows already loaded.
- In SQL mode, the disabled time range explains that the query's own dates
  apply and that re-running does not move them forward.
- A query's own `LIMIT` is respected on every surface: the Explorer, dashboard
  panels, the API, the CLI and MCP. The server returns at most the smallest of
  the statement's literal `LIMIT`, the request limit and the configured
  maximum, so `ORDER BY x DESC LIMIT 20` returns 20 rows where it returned the
  request limit before. A clamp keeps `OFFSET`, and a `LIMIT` inside a
  subquery, a CTE, a `LIMIT n BY` clause or one branch of a `UNION`,
  `EXCEPT` or `INTERSECT` is never changed; the limit applies to the set
  operation as a whole. Scripts that relied on the request limit overriding
  a smaller `LIMIT` must change the query.
- Query stats gain `limit_source` (`statement`, `request`, `default`, `max`)
  and `truncation` (`none`, `rows`, `bytes`, `unknown`). A capped query asks
  for one extra row, so `rows` is a proven cut. A source's `max_result_rows`
  setting counts as the configured maximum, and the extra row never passes
  it, so a result that fills it reports `unknown`. So does a result whose own
  `SETTINGS` let ClickHouse stop it early without an error, quoted names such
  as `` `limit` `` included. The Explorer and dashboard panels show the state
  as a chip and no longer print a limit warning when nothing was cut. The
  older `truncated` and `truncated_reason` fields stay.
- ClickHouse limits in the ClickHouse user's settings profile no longer cut
  results silently. Logchef sends its own result row and byte limits with
  every query, sends `limit`, `offset` and `skip_unavailable_shards` as 0,
  and sends every other overflow mode as `throw`, so a profile limit such as
  `max_rows_to_sort` in break mode now fails the query with an error that
  names the limit. Histograms fail when their result may be incomplete.
  Alerts reject query `SETTINGS` that can stop the query early, and live
  tail rejects a filter that holds them.
- Logchef reads the ClickHouse version again after each new connection, so
  these guarantees hold when a source's server is upgraded, rolled back or
  replaced. A query sent as the server moves to an older version can fail once
  with an error that says the server changed version. Run it again. Logchef
  does not send it again itself, because ClickHouse can fail a query after
  part of it ran. These guarantees assume one ClickHouse version behind a
  source's address at a time. With two at once, such as during a rolling
  upgrade behind a load balancer, a query can fail with that error or an
  unknown setting error, and
  `timeout_overflow_mode_leaf` (ClickHouse 23.11 and later) can go unsent, so
  a newer server's profile that sets it to `'break'` can cut a result that
  reports `truncation: none`. Every other limit stays enforced.
- Logchef's own ClickHouse queries for a table's schema, source stats, the
  table check and table creation read their whole result. Before, a profile
  `limit = 1` returned one column of a table's schema. The source's
  `max_result_rows` and `max_result_bytes` no longer apply to them.
- A source's `max_execution_time` reaches ClickHouse as configured and caps
  the request's timeout. Before, the driver replaced it with the request's
  deadline plus 5 seconds.
- A LogchefQL run no longer bakes the request limit into the SQL it reports
  as `generated_sql`; the limit applies when the query runs. The Explorer's
  Download of a LogchefQL run therefore exports up to the export maximum
  instead of stopping at the preview limit.

### Fixed

- Dashboard saves use an atomic revision check so two edits from the same
  revision cannot overwrite each other, including saves within one second.
- Editing a dashboard starts from the latest saved version, and leaving the
  page with unsaved edits asks first on reload and tab close too.
- A click on a cell no longer puts the whole escaped log line into the
  editor. It expands the row, and the hover icons no longer cover the value.
- Expanded fields in the Fields panel stay open when a query runs.
- Group By no longer shifts sideways when the fast-filter hint appears.
- Cmd/Ctrl+Enter closes the autocomplete popup before the results load.
- `logchef sql` reads SQL the way the server does. A time macro inside a
  comment no longer turns off the `--since` condition, and when the SQL ends
  in a line comment the added condition goes on a new line instead of inside
  the comment.


## [2.6.1] - 2026-10-29

This patch fixes the Explorer time range picker and makes Ask Chef count
relative times from now. There are no database migrations and no config
changes.

### Fixed
- The time range picker in the Explorer opens again. In 2.6.0, a click on
  the range did nothing.
- Ask Chef counts relative times such as "the last 20 minutes" from the
  current server time. Before, it counted them from the end of the loaded
  Explorer window, which can be old, so answers named old times as recent.

## [2.6.0] - 2026-10-28

This release makes the Explorer faster to read and to drive. A command palette
opens anywhere with Cmd/Ctrl+K, the query editor completes and checks queries
as you type, and the results table stays readable on wide sources. There are no
database migrations and no config changes.

### Upgrade notes
- A request for a missing file under `/assets/` now returns 404 instead of
  `index.html`. Hashed assets are served with
  `Cache-Control: public, max-age=31536000, immutable`, and `index.html` with
  `no-cache` and an ETag. A tab left open across an upgrade reloads once when
  it requests an asset that no longer exists.

### Added
- Command palette (Cmd/Ctrl+K) on every page, including inside the query
  editor. Go to any page you can open, Add Source, sources across teams,
  saved queries, dashboards, alerts and collections, and run actions such as
  theme, timezone, copy link and sign out.
- Scoped searches from the palette: `@team/source status>=500 last:1h` gets
  team, source and range completion, shows the scope with concrete times,
  and Enter opens the Explorer with the query running. On the Explorer, a
  complete filter over the current source's fields (`status>=500`) needs no
  `@` and runs in the current window. Other text searches the logs as a
  literal (Cmd/Ctrl+Enter).
- Ask Chef from the palette: type a question (or start with `?`) and press
  Cmd/Ctrl+Shift+Enter. The Explorer opens on the scope, and the question goes
  to the Ask Chef drawer as the first turn. The same scope continues the
  conversation. Alert rows can start an investigation. Hidden when Ask Chef
  is disabled.
- Query editor checks LogchefQL as you type: errors are underlined, unknown
  fields get a warning, and hovering a field shows its type and top values.
- Value suggestions for every field, with counts. Low-cardinality fields
  load while you type; other fields load on Ctrl+Space. Lookups are cached,
  bounded and cancelled after 1.5 seconds.
- Failed and pending values in outcome-like columns (`status`,
  `delivery_state`) get a red or amber badge. Success stays plain.

### Changed
- The Explorer shows more rows: 13 instead of 3 at 1280x720, and 19 instead
  of 8 at 1440x900. The query controls fit on one row, and the histogram is
  shorter.
- The timezone is a visible Local / UTC switch that also works in SQL mode
  and live tail. The time range picker locks, with a reason, while SQL or
  live tail controls the range.
- A tip to filter on the table's sort-key fields appears beside the query
  time, only while the query filters on none of them.
- SQL completion has one provider, so keywords no longer appear twice.
  Columns come first after `SELECT` and `WHERE`, and values are suggested
  inside string literals.
- Results table: timestamps show in full at the column's precision without
  the offset, `Date` values show the calendar date with no timezone shift,
  column widths follow the displayed content, readable fields come before
  opaque identifiers, and identifiers truncate in the middle so both ends
  stay visible.
- Source inspection leads with recent activity and storage totals, then the
  details, schema and a collapsed `CREATE TABLE`.
- Admin and account pages, and the source forms, use one page layout with
  one primary action each.
- Pages without a query editor no longer download the editor bundle: the
  Teams page loads 742 KB of JavaScript instead of 5,732 KB, and the build
  output is 7.5 MB instead of 19 MB. The Explorer starts its first query
  sooner.

### Fixed
- The timezone switch had no effect in SQL mode and live tail.
- The time range picker could change the range while SQL or live tail owned
  it.
- Copying `CREATE TABLE` failed on plain-HTTP deployments.
- Source activity offered a Retry that could not succeed when the sort key
  does not start with the timestamp.
- Column headers truncated short column names, and several icon buttons had
  no accessible name.

## [2.5.0] - 2026-10-23

This release fixes Explorer navigation, hardens security and makes alerts and
exports reliable. It adds few features. Metadata migrations run automatically
at startup: SQLite to version 38 and Postgres to version 12. Back up the
metadata database before upgrading. On SQLite, sessions stored with a non-UTC
timestamp are revoked, so some users must sign in again.

### Upgrade notes
- The shipped `config.toml` is now a production sample. It sets
  `secure_cookie = true`, leaves OIDC commented out and leaves
  `api_token_secret` empty. Logchef refuses to start until you set the secret.
  Set `secure_cookie = false` if you serve Logchef over plain HTTP. The local
  dev stack uses `dev/config.toml`.
- Alert webhooks reject private, loopback, link-local, CGNAT and IPv6
  translation destinations by default, and do not follow redirects. Allow
  internal receivers with `alerts.webhook_allowed_hosts`.
- Prometheus metrics no longer have the `user_email` label. Update dashboards
  that group by it.
- A `--config` file that Logchef cannot read now stops startup, instead of
  falling back to defaults.
- Only a signed-in session can change the frontend URL in the Admin UI, not an
  API token. Base URLs must be absolute `http` or `https` URLs.
- Request logs, `request error` and `panic recovered` logs use a redacted
  `route` template instead of the raw `path`. Update dashboards and alerts that
  filter on `path`.
- Query template blocks without variables, such as `[[ AND active = true ]]`,
  keep their brackets so SQL arrays survive. Remove the brackets or add a
  variable to such queries.

### Added
- `export.instance_id` gives each replica an identity, so Logchef can recover
  its interrupted exports at once instead of waiting for the age-based
  fallback.
- Alert history shows the delivery state of each notification target. A retry
  sends again only to the targets that failed.
- When SSO is the only sign-in method, the login page sends users straight to
  the identity provider. It still shows the page after a logout or a failed
  sign-in (#190).

### Changed
- Explorer has one owner for navigation and the URL, and one for query runs.
  Visible results:
  - A page load runs the query once.
  - Explorer picks a connected source first.
  - A bare URL gets its query written back.
  - Back and Forward restore the right view.
  - Window, zoom and limit changes rerun the last query that ran, not unrun
    editor text.
  - An edited saved query stays selected and offers Update.
  - A link to a team you cannot access shows a message and runs nothing.
  - A link to an unavailable source opens a fallback source, names both
    sources and does not run the linked query.
- Source lists serve health from provider caches, and queries no longer check
  the source live before each run.
- Local admin emails use the same validation as `admin_emails`. Domains
  without a dot, such as `admin@localhost`, fail at startup.
- Startup now fails when a config file passed with `--config` is missing,
  unreadable or malformed, and when the default `config.toml` is unreadable or
  malformed. Before, the server ignored the problem and ran on defaults.
- Config file keys are normalized to lowercase before environment overrides
  are applied. A key such as `[Server] Port` takes effect, and environment
  overrides preserve other values in that section. File keys or sections that
  differ only in case are rejected.
- Non-empty `server.frontend_url`, `alerts.frontend_url`, `alerts.external_url`,
  and `ai.base_url` settings require an absolute http(s) URL with a host.

### Security
- OIDC login uses PKCE (S256), binds its nonce to a private cookie, bounds
  callback requests and rejects padded email claims.
- An API token with `users:write` can no longer grant admin. Logchef serializes
  role changes, so concurrent requests cannot demote or remove the last admin.
- ClickHouse alert queries must be a single `SELECT`, and they run exactly as
  validated.
- Query template variables are escaped for each query language.
- Logs no longer contain share tokens, credentials or request paths with
  secrets. API tokens cannot read secret settings, and error responses no
  longer expose backend details.
- The login rate limiter has bounded memory. Account emails are capped at 254
  bytes.

### Fixed
- SQLite stores timestamps in UTC, so session limits, expiry and alert
  schedules compare correctly.
- Alerts keep their firing state and cap delivery retries.
  Interrupted deliveries are recovered, shutdown no longer records false
  evaluation errors, and duplicate legacy firings are pruned.
- A hung ClickHouse server no longer stalls other queries and health checks.
- Exports are safe across replicas and restarts.
- Provisioning no longer deadlocks with admin deletes. Duplicate team-source
  links and team members are no-ops.
- Collections and their owners are created atomically. Postgres records each
  migration in the same transaction as its schema change.
- Query errors return the correct HTTP status codes.
- The web UI shows one toast per failure, not two. Late responses no longer
  overwrite newer state in alerts, the timeline, live tail, the save-query
  dialog and team settings.
- Sharing a query in SQL mode no longer fails with HTTP 400.
- Recognize optional blocks by balanced brackets and a variable, including
  quoted variables, using each query language's string and comment syntax.
  Ignore variables in comments and preserve SQL arrays that do not meet the
  optional-block rule.
- Process optional blocks in streaming and background exports when no variables
  are supplied, matching Explore queries.
- Webhook delivery history records the HTTP status without the response body.
- Alert queries that return `UInt8` and other ClickHouse integer and float
  widths are evaluated instead of failing.
- Webhook requests share one client with a timeout and bounded response reads.
- Stopping the server cancels running alert evaluations before shutdown.

## [2.4.0] - 2026-10-13

VictoriaLogs windowed search is opt-in. Enable it in the source form or
provisioning file to use streamed progress, newest-first pages, and window retries.

### Added
- Opt-in VictoriaLogs windowed search returns partial results newest first,
  with Load older, Stop, and individual window skip and retry controls (#116).
  Stream selection narrows searches without changing the query text.
- Background window counts provide totals, histogram data, and count coverage.
  An exhaustive first page builds its histogram from returned rows instead.
  Retry failed counts in one action without recounting completed windows.
- VictoriaLogs source forms and provisioning expose window concurrency,
  schema and sidebar lookbacks, sidebar value limits, and histogram visibility.

### Changed
- Windowed pages use a timestamp boundary to limit full-row sorting while
  preserving timestamp ties and identical duplicate logs. Rerun existing
  searches after upgrading because the cursor format changed.
- Optimizer-enabled schema discovery defaults to five minutes instead of
  24 hours. Set `schema_lookback_seconds` higher if rare fields are missing.

### Fixed
- A short page caused by an incorrect VictoriaLogs timestamp boundary no
  longer silently ends the window. Logchef rereads the full window before
  reporting completion.
- Successful window retries restore search completion when no gaps remain.
  Standard query and histogram endpoints validate stream filters consistently
  and reject them for sources other than VictoriaLogs.

## [2.3.2] - 2026-10-08

Shared collections can be shared with whole teams. Metadata migrations run
automatically at startup: SQLite to version 34 and Postgres to version 9.
Back up the metadata database before upgrading.

### Added
- **Share a collection with a team.** Owners choose **Share with team** to give
  every current team member the collection Member role. Membership is live:
  people who join the team see the collection, and people who leave lose it
  unless they have another share or a direct membership. A team share never
  grants Editor or Owner rights, and a direct role takes precedence. Owners can
  share with teams they belong to; global admins can share their own
  collections with any team. Owners can remove a share even after leaving the
  team ([#114](https://github.com/mr-karan/logchef/issues/114)).

### Changed
- Team shares never grant source access. Running, pinning, and editing a query
  still need access to its source; other items show a lock icon. A collection
  shared through several teams and a direct membership appears once.
- Collections report `team_count` beside `member_count`. `member_count` still
  counts direct members only, owners included.

### Fixed
- SQLite alerts now evaluate at their configured interval instead of waiting
  for the cutoff date to change. Existing timestamps need no migration (#124).
- Helm deployments now preserve all configuration sections, use persistent
  credentials and Dex storage, and support configurable security contexts.
  See `deployment/helm/README.md` before upgrading an existing chart.
- The MCP investigation panel now applies each new `open_investigation` call
  (source, team, filter and time range) and runs the query, instead of keeping
  the previous results. Opening the panel runs its first query.
- MCP tools declare themselves read-only, non-destructive and closed-world.
  They previously advertised the library defaults (destructive, open-world),
  which can make hosts ask for confirmation before every read.

- `GET /api/v1/collections/:id` returns the member and item counts instead of
  zero, so the detail and the list agree.
- The collection header no longer shows counts twice, such as "3 3 items".
- Pages without a team in the URL, such as the Library, no longer open Access
  Denied after someone removes you from your last-used team. On load, Logchef
  checks the saved team against your current teams and switches to one you
  still belong to, or clears the selection if none remain.

## [2.3.1] - 2026-10-07

### Fixed
- OAuth token and revocation responses now carry `Cache-Control: no-store`.
- A read-only demo instance can approve an OAuth connection and revoke a
  connected app; every other write stays blocked.
- Handlers no longer pass the HTTP server's pooled request context to
  database and datasource calls, which raced with server start and shutdown.

### Changed
- zitadel/oidc v3.51.13, which includes the upstream fix for its audience
  decoder panic.

## [2.3.0] - 2026-10-07

Logchef 2.3 can now be its own OAuth server for agents and the CLI, and serves
MCP at `/mcp` from the same process. Claude Code, Codex, Cursor and other MCP
hosts connect with a browser approval instead of a pasted token. This release
adds database migration 33; back up the metadata database before upgrading.

### Added
- **Built-in MCP endpoint.** With OAuth enabled, `<server.public_url>/mcp`
  serves the read tools for profile, teams, sources, schema, LogchefQL and SQL
  queries, histograms, field values, log context, saved queries and alerts,
  plus `compare_windows`, `top_values` and an investigation panel for hosts
  that render MCP Apps. Tool calls use the same access checks and query limits
  as the HTTP API. The separate logchef-mcp server is no longer needed.
- **Logchef OAuth.** Set `server.public_url` and `[auth.oauth] enabled = true`
  to let agents and the CLI sign in through a consent page after the normal
  Logchef login (local or OIDC). Authorization code with S256 PKCE, rotating
  refresh tokens, and tokens bound to either the API or `/mcp`. Users review
  and revoke grants under Settings → Connected apps.
- **Built-in MCP clients.** Claude Code, Codex and Cursor connect with the
  built-in client ID `logchef-mcp`; hosted web clients such as Claude.ai and
  ChatGPT are configured under `[[auth.oauth.clients]]`.
- **Split UI and API hosts.** `server.browser_url` puts the consent page on a
  UI host behind an SSO proxy while the CLI and agents use `server.public_url`.
- **`logchef agent setup`** prints the steps to connect a coding agent.
- `query.mcp_call_timeout_seconds` (default 60) bounds each MCP tool call.

### Changed
- **`logchef auth` signs in through Logchef OAuth** and needs a server with
  OAuth enabled. `--no-browser` prints the URL instead of opening a browser,
  and `auth --logout` revokes the grant on the server. API tokens (`--token`,
  `LOGCHEF_AUTH_TOKEN`) work as before.
- OAuth tokens get team membership access only, also for admins. Admin
  sessions and API tokens are unchanged.
- LogchefQL accepts RFC3339 and fractional-second time ranges on ClickHouse.
- Team and source access checks now run in the server core for every caller.
  An unknown path under a source that is not linked to the team returns 404,
  and rate-limited routes report the limit before the link check.

### Fixed
- A saved query or alert that does not exist or is not visible returned 200
  with empty data, and alert history returned 500. They now return 404.
- Collection errors (403, 404, 409) were reported as 500.
- A ClickHouse server that accepted connections but never answered held every
  query for the full dial timeout. Queries now stop at their own deadline.
- `logchef doctor` reported a saved token's expiry when `--token` overrode it.
- An invalid alert test query returns 400 instead of 500.

### Removed
- `POST /api/v1/cli/token` and the `oidc.cli_client_id` setting. Existing
  configs that still set `cli_client_id` load unchanged.

### Upgrade notes
- Back up the metadata database: migration 33 adds the OAuth tables.
- Update the CLI to 0.3.0. Older CLIs cannot sign in to this server and
  report that `oidc.cli_client_id` is not set; ignore that message and
  upgrade. Their saved sessions keep working until they expire.

## [2.2.0] - 2026-09-29

Logchef 2.2 can run under a subpath behind a reverse proxy and completes the
Simplified Chinese interface for sources, access, admin, and library views. The
server moved to Fiber v3. There are no database migrations.

### Added
- **Serve Logchef under a subpath** behind a reverse proxy, such as
  `https://example.com/logchef/`. Set `server.frontend_url` to the public URL,
  including the subpath, and have the proxy remove the prefix. The new
  Operations → Reverse Proxy page has nginx, Caddy, and Traefik examples
  ([#108](https://github.com/mr-karan/logchef/issues/108)).
- **More of the interface is translated.** Add Source, source management and
  inspection, Access, Admin settings, query activity, Library views, route
  titles, and shared widgets such as the date picker and token-scope picker
  now use translation keys, with Simplified Chinese translations. Other
  languages show English for these new messages until they are translated
  ([#103](https://github.com/mr-karan/logchef/issues/103)).

### Changed
- Auth cookies use the path of `server.frontend_url`. Deployments at `/` are
  unchanged.
- `logchef open` keeps the path of the server URL, so it works with a subpath.
- Building from source needs Go 1.27. The HTTP server moved from Fiber v2 to
  Fiber v3, and all Go, frontend, docs, and CLI dependencies are on their
  latest releases.
- Docker images use Alpine 3.24.2.

## [2.1.0] - 2026-09-24

Logchef 2.1 makes the Explorer usable on sources with hundreds or thousands of
fields, adds eleven interface languages, and ships a Helm chart. There are no
database migrations; read the upgrade notes for a few behavior changes.

On wide VictoriaLogs sources, the results table, Fields sidebar, and Group by
picker no longer render every field in the schema:

| | Before | 2.1.0 |
| --- | ---: | ---: |
| First rows, 3,000-field source | 42 s | 1.6 s |
| Memory, 1,000 rows with all columns shown | 1.8 GB | 73 MB |
| Switch to 1,000 rows per page | 17 s | 0.4 s |
| Open Group by | 8 s | 0.09 s |

Medians of five runs on one machine. Method and fixtures are in
`frontend/docs/table-performance.md`.

### Added
- **Interface languages.** English, Chinese (Simplified and Traditional),
  Spanish, French, German, Brazilian Portuguese, Japanese, Korean, Hindi, and
  Italian, under Settings → Preferences. The choice is saved to your account.
  Non-English translations are first drafts; corrections are welcome.
- **Helm chart.** `deployment/helm` deploys Logchef with Dex and ClickHouse,
  with optional Ingress or Gateway API routes.
- **Bedrock reasoning effort.** `ai.reasoning_effort` (`none`, `low`, `medium`,
  `high`, `xhigh`, `max`) for reasoning-capable Bedrock models. AI requests can
  now run for up to 90 seconds.
- **Show more in the Fields sidebar**, which lists 100 fields at a time. Search
  covers all fields.
- **Searchable Group by picker.**

### Changed
- The table renders only the columns in view, and cell actions appear on hover
  or focus instead of on every cell
  ([#104](https://github.com/mr-karan/logchef/pull/104),
  [#107](https://github.com/mr-karan/logchef/pull/107)).
- VictoriaLogs sources show six columns by default. New fields from a query are
  no longer added as visible columns.
- "Rows read" and "bytes read" report what ClickHouse scanned, not the number
  of rows returned.
- LogchefQL results include their parsed conditions, removing a second
  translate request per query.
- Cancelled and timed-out queries return `408` instead of `500`.
- Histograms over 5,000 buckets or 16 MiB are rejected with a hint to widen the
  interval, instead of returning partial results.

### Fixed
- Large integers and precise decimals are no longer rounded in the browser.
- Timestamps keep nanosecond precision in sorting, surrounding logs, and field
  values.
- LogchefQL keeps number literals exact, compiles `= null` and `!= null` to
  null checks, and rejects malformed queries instead of dropping conditions.
- ClickHouse JSON, Dynamic, Variant, map, and byte-array values render the same
  in buffered and streamed results.
- Enum fields show their values, including empty ones, in the sidebar.
- `logchef_query_total` no longer counts each query twice.
- VictoriaLogs alerts read the metric value instead of a label
  ([#105](https://github.com/mr-karan/logchef/issues/105)).
- Live tail keeps up with bursts of rows that share a timestamp.
- Saved queries: "Save as new" always creates a new query, double-clicking Save
  no longer creates duplicates, and template variables are escaped correctly.
- The generated SQL uses the selected timezone for its time range.
- Log rows open their detail panel on click again.
- Short column names such as `level` are no longer truncated to one letter.
- The ClickHouse source form's auth toggle works again.
- Navigating no longer bounces you back to a previously open view.
- Sidebar fields you collapse stay collapsed while others load.

### Upgrade notes
- **No database migrations.**
- **VictoriaLogs column visibility resets once.** Visibility saved by older
  versions is discarded and replaced by the six-column default. Column order
  and widths are kept. ClickHouse sources are unaffected.
- **Stricter LogchefQL.** Quote numbers compared with string fields
  (`status_text="500"`). `>`, `<`, and `~` with `null` are errors; use
  `= null` or `!= null`. Update saved queries and alerts that rely on the old
  behavior.
- **SQL histograms** using `GROUP BY`, `DISTINCT`, or set operations must
  select the timestamp column explicitly.
- **Histogram concurrency.** `query.max_concurrent_per_user` and
  `query.max_concurrent_global` now apply to previews and histograms
  separately, so histograms can return `429` under load.
  `dashboard_cache.max_concurrent_fills` also caps dashboard cache fills per
  user.
- **Metrics.** `logchef_query_total` roughly halves because of the double-count
  fix. Adjust dashboards and alerts.
- **Helm.** The chart defaults are for evaluation. For production, pin
  `logchef.image.tag: v2.1.0` and replace the default OIDC client secret and
  Dex demo users.
- **Building from source** requires Go 1.26.

Thanks to [@AndreyCreativecode](https://github.com/AndreyCreativecode) for
reporting and profiling the wide-schema slowdown
([#106](https://github.com/mr-karan/logchef/issues/106)) and contributing the
sidebar and Group by fixes in
[#107](https://github.com/mr-karan/logchef/pull/107).

## [2.0.2] - 2026-08-08

### Fixed
- **VictoriaLogs queries from Explore.** Running a valid LogchefQL filter no
  longer passes through the legacy ClickHouse-only SQL preflight, which rejected
  VictoriaLogs sources with `Missing required parameters` before the real query
  request could be sent.
- **CLI errors from streamed queries.** The CLI now recognizes standard error
  envelopes returned after a streaming response has committed HTTP 200 and
  surfaces the server's database error instead of a misleading response parsing
  failure.

## [2.0.1] - 2026-08-08

### Added
- **Runtime demo login credential disclosure.** Deployments can now opt in
  with `[demo] show_login_credentials = true` (or
  `LOGCHEF_DEMO__SHOW_LOGIN_CREDENTIALS=true`) to expose the configured local
  authentication credentials through runtime metadata and display/prefill them
  on the login page. The option is disabled by default because enabling it
  intentionally makes those credentials public.

## [2.0.0] - 2026-08-08

Logchef 2.0 is the largest release in the project's history. It grows Logchef
from a ClickHouse log explorer into a multi-datasource log exploration platform,
with **VictoriaLogs now a first-class datasource** beside ClickHouse. Point
Logchef at either backend and use the same explorer, LogchefQL workflow, access
control, dashboards, alerts, and live tail — without splitting your team across
separate tools.

This is much more than a connector release:

- **Run Logchef without an external login provider.** Built-in email + password
  auth means you can stand it up with zero OIDC setup — and if you do use SSO, it
  can now create users automatically on their first login.
- **Watch logs live.** Turn on live tail and matching rows stream in as they
  arrive, on either backend.
- **Dashboards, brand new in 2.0.** Assemble multi-panel operational views by
  dragging and resizing panels directly on the grid. Mix time-series, stat,
  table, and category-breakdown panels; choose line, area, bar, horizontal
  bar, or donut visualizations; preview queries while you build; and combine
  ClickHouse and VictoriaLogs panels on the same dashboard.
- **A much stronger CLI (v0.2.1).** New `explain`, `histogram`, `fields`,
  `doctor`, and `open` commands, live-tail streaming in your terminal, and full
  VictoriaLogs support. It also adds a startup banner and update notifications.
  See the CLI v0.2.1 notes below.
- **Faster on big results, and hardened throughout.** Large query results now
  stream instead of buffering in memory, and a broad security and reliability
  pass tightened dashboards, the VictoriaLogs connector, and query handling.

**Before upgrading:** deployments that provision sources from `provisioning.toml`
must migrate the source definitions to the new datasource-neutral format. The
exact before/after example is in [Breaking changes](#breaking-changes). Database
migrations still run automatically.

Full details below.

### Added
- **VictoriaLogs datasource.** Add a VictoriaLogs source (base URL, auth mode:
  none/basic/bearer, optional multi-tenant `account_id`/`project_id`, and an
  optional immutable scope query applied server-side to every query). Query it in
  LogchefQL (compiled to LogsQL) or write native LogsQL directly. Alerts support
  both a LogchefQL condition builder (with a field-and-aggregate picker) and
  native LogsQL aggregation queries. See the
  [VictoriaLogs guide](https://logchef.app/tutorials/victorialogs/). Log context
  ("surrounding logs") and streamed exports/downloads remain ClickHouse-only
  for now.
- **Datasource capability model.** Each source now advertises a capability set
  (`schema_inspection`, `histogram`, `field_values`, `source_inspection`,
  `ai_sql_generation`, `log_context`, `exports`, `live_tail`) that both the API
  and UI gate on, instead of hardcoded source-type checks. ClickHouse supports
  all eight; VictoriaLogs supports all except `log_context` and `exports`.
- **Built-in local authentication.** Set `[auth.local]` (`enabled`,
  `admin_email`, `admin_password`, or the matching `LOGCHEF_AUTH__LOCAL__*` env
  vars) to run Logchef with email+password auth, with or without OIDC. The
  login page shows whichever are configured. Logins are rate-limited per IP and
  per email. The bootstrap admin's password is reconciled on every startup, so
  rotation is a config change plus restart; there is no self-service password
  change yet. See [Local authentication](https://logchef.app/getting-started/configuration/#local-authentication-run-without-oidc).
- **SSO auto-provisioning (JIT user creation).** With `[auth.auto_provision]`
  (`enabled`, `allowed_domains`, `default_team_ids`, or the matching
  `LOGCHEF_AUTH__AUTO_PROVISION__*` env vars), a first-time OIDC login from an
  allowed email domain creates the user automatically instead of failing with
  "user not found". Off by default; `allowed_domains` is required when enabled
  and matched exactly (case-insensitive, no subdomains/wildcards). New users
  are always regular members (never admins), created after the
  `email_verified` check, joined to `default_team_ids` best-effort as role
  `member`, and left unmanaged by declarative provisioning. Browser login
  only; the CLI token exchange still requires an existing user. (Closes #34)
- **Live tail.** A **Live** toggle in the explorer streams matching rows in real
  time over SSE. ClickHouse sources are polled (`[tail] poll_interval`, default
  2s); VictoriaLogs sources proxy VictoriaLogs' native tail stream directly.
  Available in LogchefQL mode on any source, and in native mode on VictoriaLogs
  (LogsQL), but not available for raw ClickHouse SQL. Guardrails:
  `max_per_user`, `max_global`, `session_ttl`, `max_rows_per_sec` under `[tail]`.
- **Dashboards.** A new module for building operational views from log queries,
  across ClickHouse and VictoriaLogs sources on the same grid. Editing is
  direct manipulation: drag a panel by its header to move it, drag its corner
  to resize, and build or edit panels in a full-height drawer with a live query
  preview. Panel types cover time series (line, area, or bars — stacked or
  grouped), stats, tables, and category breakdowns rendered as horizontal bars
  or a donut chart.
- **AI query generation for every supported query mode.** The assistant selects
  LogchefQL, ClickHouse SQL, or LogsQL from the source and editor mode, validates
  the generated query, and makes one repair attempt when it can identify a
  syntax error.
- **Native AWS Bedrock AI provider.** Use Bedrock through the AWS credential
  chain alongside OpenAI-compatible providers.
- **Dashboard result caching.** Dashboards cache panel query results
  server-side, per dashboard (default 10-minute TTL, configurable per dashboard,
  `0` = off), so a wall of auto-refreshing panels collapses to a single backend
  hit per TTL window instead of N panels × M viewers hammering
  ClickHouse/VictoriaLogs. Tunable via `[dashboard_cache]`; only dashboard
  panels are cached (ad-hoc explorer queries never are), and relative ranges are
  snapped to the TTL bucket so repeat views actually hit. Metrics under
  `logchef_dashboard_cache_*`.
- **Persistent query history & usage analytics.** Executed queries are recorded
  per user — browse your recent queries in the explorer and via `logchef
  history` in the CLI. Admins get a **Query Activity** view: recent activity
  across all users, plus all-time usage analytics (top sources, top users, query
  volume over time) backed by a non-pruned daily rollup.
- **Per-source ClickHouse query settings.** A source can pin ClickHouse query
  settings — `max_execution_time`, result/read row & byte caps, `readonly`,
  overflow mode — applied to every query on that source, as hard guardrails for
  shared clusters. Set them in the source form's advanced section.
- **Client-side column filters** in the results table. Click a column header's
  filter icon to narrow currently-loaded rows by a contains match, or a
  comparison (`>`, `>=`, `<`, `<=`, `=`) on numeric columns. No extra query is
  sent; filters reset on the next run. (Closes #4)
- **Renovate**: automated dependency update PRs for Go, npm, Cargo, and GitHub
  Actions, grouped by ecosystem with weekly scheduling. (Closes #62)

### Changed
- **Source credentials are never echoed back in API responses.** Source
  connection payloads now carry a `has_password` flag instead of the stored
  credential; blank credentials on update mean "keep existing" for both
  ClickHouse and VictoriaLogs providers. (Closes #49)
- **Explore mode naming is backend-neutral.** The editor's native mode is now
  called `native` (state `nativeQuery`) instead of the ClickHouse-era `sql`;
  old URLs, drafts, and query-share payloads with the legacy `sql` value still
  load correctly. Server contracts are unchanged. (Closes #46)
- **Histogram zero-fill.** Sparse or grouped time-series data (explorer and
  dashboard panels alike) now fills gaps between the first and last bucket with
  zero-count rows, so a sparse or grouped series renders as a continuous chart
  instead of floating bars.
- **Dashboard timezone handling.** Time-series panels align histogram buckets to
  the viewer's local timezone; table/stat panels are pinned to a UTC query
  internally so their time window no longer shifts for non-UTC viewers.
- **Streaming large query responses.** Preview query responses for ClickHouse
  sources now stream row-by-row instead of buffering the full JSON result in
  memory, removing a memory-spike path on large result sets. The response shape
  is unchanged. VictoriaLogs keeps the buffered path. (Closes #51)
- **Source Stats scales more predictably.** Metadata inspection and recent
  activity load separately. Activity is bounded to recent data, cached, and
  refreshed independently so it does not hold up the rest of the page.

### Fixed
- **Deleting a user now deletes their sessions too**: previously a removed
  user's existing session kept working until natural expiry. Expired sessions
  are also swept by the existing 15-minute background maintenance loop, which
  now shuts down cleanly on server stop. (Closes #53)
- **Condition-mode alerts aggregate over a real field.** `sum`/`avg`/`min`/`max`
  previously compiled against a literal `value` column on both backends and
  silently misbehaved on datasets without that field. The condition builder now
  has a field selector (schema-backed) and refuses to save without one. (Closes #43)
- **ClickHouse query results no longer lose their columns** on the alert
  evaluation path: a variable-shadowing bug zeroed out `columnsInfo` for every
  result, which the preview path masked but alert evaluation did not, failing
  any alert whose query returned rows. Present since the 1.7 query-path
  refactor; backported.
- **LogchefQL-to-SQL translate returns 400, not a silently-dropped `full_sql`**,
  on malformed time-range formats. (Closes #82)
- **Query-timeout detection for metrics is accurate**: ClickHouse timeout
  classification no longer relies on brittle string matching. (Closes #54)
- **The grouped-histogram legend no longer clips** in the explorer. (Closes #38)
- **Grouped histograms preserve their identity and totals.** Empty, null, and
  literal group values remain distinct, and capped series are folded into an
  exact `Other` remainder.
- **Saved-query language validation is reliable.** Invalid LogchefQL content is
  rejected before save, while valid native ClickHouse SQL and LogsQL are not
  rejected by overly strict local parsing.
- **Explore URLs no longer leak LogchefQL into native mode.** URL mode now wins
  over a saved draft, and switching modes resynchronizes the editor content.
- **AI query requests are more robust.** Each generation and repair attempt has
  its own timeout, Bedrock validates its model configuration before requests,
  code-fence tags are removed, and Bedrock requests are compatible with Sonnet
  5 temperature requirements.
- **Exports return a clean 400** (and the Download button hides) on sources
  that don't support them, instead of a 500 or a job that fails asynchronously
  after returning 202.

### Security
- **Opt-in rate limiting.** `[rate_limit]` adds per-IP and global limits on the
  unauthenticated auth/token endpoints and a per-user limit on query endpoints.
  Disabled by default (per-IP limiting needs trusted-proxy config to attribute
  the real client). Rejections counted under `logchef_rate_limit_rejections_total`.
- **Trusted-proxy client-IP resolution.** `[server] trusted_proxies` +
  `proxy_header` make `X-Forwarded-For` handling safe behind a reverse proxy: the
  forwarded header is read only when the direct peer is a configured trusted
  proxy (so it can't be spoofed), and invalid or overly-broad entries
  (`0.0.0.0/0`, `::/0`) are rejected at startup.
- **Dashboards hardening.** Fixes a stored XSS in the time-series crosshair
  tooltip, where grouped-series labels are attacker-controllable log values —
  they are now escaped. Cross-dashboard save corruption is isolated, and the
  concurrent-save clobber is closed with an optimistic-concurrency precondition
  (an `updated_at` mismatch returns `409` instead of overwriting a newer save).
  Panel LogsQL is dispatched per panel. Cross-team authorization is reworked:
  dashboards are visible from any team with per-panel redaction (a viewer sees
  only panels whose source they can reach), cross-team edits are blocked, and
  dangling team/source references and corrupt panel blobs are rejected and
  isolated rather than failing the whole dashboard. (Closes #119, #120)
- **VictoriaLogs provider hardening.** Custom headers can no longer override the
  computed auth/tenant headers or survive a switch to auth mode `none`
  (credential-leak fix), and switching auth mode no longer resurrects a stale
  credential. Connection validation now probes the real query path, not just
  field listing. LogsQL generation quotes the field names VictoriaLogs requires
  quoting (`@timestamp`, reserved words), and histogram series cap/labeling is
  corrected. The alert-lookback heuristic handles compound field names, nested
  `options(...)`, and top-level `OR` / negated `_time:`. A live-tail goroutine
  leak and a dropped-batch-on-cancel are fixed, and read deadlines are added to
  the histogram, schema, and test-alert request paths.

### Removed
- **Dead chip-based column filter component** in the results table, superseded
  by the new column-header filters. (Closes #32)

### Internal
- **Datasource provider refactor.** Sources moved from ClickHouse-shaped fields
  to a generic `connection_config` JSON blob keyed by `source_type`
  (`clickhouse` | `victorialogs`), with LogchefQL compilation, query execution,
  and inspection unified behind the provider layer.
- **golangci-lint debt cleared**: `just check` passes clean. (Closes #83)
- Nix flake files removed; Astro build cache untracked; Starlight social config
  fixed for the v0.33+ array format.
- VictoriaLogs real-instance integration suite and CI job; VictoriaLogs browser
  e2e scenario; host-network Docker Compose variant for local testing.
- **Dependency sweep.** Go and frontend dependencies bumped to latest — Go:
  `x/crypto`, `go-oidc`, Fiber 2.52.14, `clickhouse-sql-parser`; frontend: Pinia
  4, `vue`/`vue-router`/`reka-ui`/`vite`/`vitest`/`tailwind`/`zod`. Swept manually for this
  release; Renovate keeps them current afterward.

### Breaking changes
- **`provisioning.toml` source format changed.** Each `[[sources]]` now requires
  a `source_type` and a nested `[sources.connection]` block. The old flat layout
  (connection fields at the top level of `[[sources]]`) no longer parses, and the
  server **exits on startup** if it finds it (with a message pointing you here).
  If you provision sources via config, convert them before upgrading — teams,
  members, and non-connection fields (`description`, `ttl_days`, `meta_ts_field`)
  are unchanged:

  ```toml
  # Before (pre-2.0)
  [[sources]]
  name = "Production Logs"
  host = "clickhouse.internal:9000"
  database = "logs"
  table_name = "otel_logs"

  # After (2.0)
  [[sources]]
  name = "Production Logs"
  source_type = "clickhouse"

  [sources.connection]
  host = "clickhouse.internal:9000"
  database = "logs"
  table_name = "otel_logs"
  ```

  See the [provisioning guide](https://logchef.app/getting-started/provisioning/).

### Migration notes
| Backend | Migration | What it does |
|---------|-----------|---------------|
| SQLite | 000025 | Generalizes `sources` into a datasource-neutral shape: connection details move into `connection_config` JSON, discriminated by `source_type` (`clickhouse` \| `victorialogs`). |
| SQLite | 000026 | Adds `query_language` / `editor_mode` to `saved_queries` and `alerts`, backfilled from the legacy `query_type`. |
| SQLite | 000027 | Drops the legacy `query_type` column now that `query_language`/`editor_mode` are authoritative. |
| SQLite | 000028 | Adds `users.password_hash` (nullable; NULL means OIDC-only) for local authentication. |
| SQLite | 000029 | Creates `dashboards` (`panels_json` blob; `created_by` nulled, not cascaded, on user deletion). |
| SQLite | 000030 | Normalizes user emails to lowercase and enforces case-insensitive uniqueness; the migration stops for manual resolution if case-only duplicate accounts already exist. |
| SQLite | 000031 | Adds `query_history` (per-user executed-query log, capped at 200 rows/user). |
| SQLite | 000032 | Adds `query_stats_daily` (non-pruned daily usage rollup backing admin analytics). |
| Postgres | 000002-000007 | Mirrors the datasource, local-auth, dashboards, email-normalization, query-history, and usage-rollup migrations for the Postgres backend. |

All migrations apply automatically on upgrade; no manual steps required.

## [1.7.0] - 2026-07-06

Logchef 1.7 makes the **metadata store pluggable**: alongside the default
single-binary SQLite, you can now run an **opt-in Postgres backend** so multiple
replicas share state behind a load balancer for high availability. It also ships
a **redesigned Library** for saved queries and collections with a real
permission model (`owner` / `editor` / `member` + delegated edit), turns
**`alerts.enabled`** into a proper server-wide switch, surfaces **token expiry**
across UI / API / CLI, adds an admin **"All Queries"** browse, and clears a wave
of UX bugs. Under the hood: Go 1.26, a backend-agnostic store contract validated
by a conformance suite that runs against both databases, and audit-driven
hardening. **Breaking:** the Library URL consolidation (see below).

### Added
- **Pluggable Postgres metadata backend (opt-in).** Application metadata
  (users, teams, sources, saved queries, collections, alerts, API tokens,
  settings, sessions, export jobs, query shares) can now live in Postgres
  instead of SQLite, so multiple replicas can serve any request off shared
  state. **SQLite remains the default**; the zero-config single-binary start is
  unchanged. Select with `database.driver = "postgres"` and a `[postgres]` DSN
  (or `LOGCHEF_DATABASE__DRIVER` / `LOGCHEF_POSTGRES__DSN`). Startup migrations
  take a PostgreSQL advisory lock so concurrent replica boots don't race. Your
  logs always stay in ClickHouse and are unaffected.
  ([#96](https://github.com/mr-karan/logchef/pull/96)) See the
  [Database Backends & HA guide](https://logchef.app/operations/database-backends/).
- **`alerts.enabled` server switch.** Alerting can be disabled globally
  (`alerts.enabled = false` / `LOGCHEF_ALERTS__ENABLED=false`). When off, every
  alert endpoint returns a clear `503`, and `/api/v1/meta` exposes
  `alerts_enabled` so the UI hides alerting entirely.
  ([#98](https://github.com/mr-karan/logchef/pull/98))
- **"All Queries" browse view for admins**: `GET /api/v1/saved-queries?scope=all`
  (global-admin only) lists every saved query, including ones not reachable via
  any collection, each marked `runnable` for the caller (sources you can't reach
  show locked). Closes a gap where such queries had no browse surface. The
  default (source-gated) response used by the explorer and CLI is unchanged.
- **Redesigned Library.** The three saved-query / collection views collapse
  into a single `/logs/library` (collections rail + detail pane). Collections
  gain an **editor** role (`owner` / `editor` / `member`), and saved-query edit
  is **delegated**: creator, global admin, or an owner/editor of a shared
  collection containing the query can edit it (delete stays creator/admin-only).
  The Save dialog gains an inline collection picker, and the server sends
  `can_edit` / `can_delete` hints so the UI only offers actions that will work.
- **Curate collections without owning them.** Adding, moving, and removing
  queries in a shared collection is now open to any participant
  (owner / editor / member). Managing the collection itself (rename, delete,
  members) stays owner-only.
- **Collection detail upgrades**: pin an existing saved query via an "Add query"
  searchable picker, "Move to another collection" per query, and a "Created by"
  column showing each query's author.
- **Type-to-filter pickers + searchable, sortable tables** across member and
  resource management. A reusable searchable picker replaces plain dropdowns
  (invite a collection member, add a service account to a team), and the Manage
  Sources and team-member tables gain a search box and sortable columns.
- **Token expiry surfaced everywhere**: the service-tokens admin page shows the
  same expiry status as the profile API-token list (never expires / expires /
  expiring soon / expired) via a shared helper; the API-token model gains a
  computed `expired` flag; and the CLI flags an expired saved token in
  `logchef auth current`.

### Changed
- **Backend-agnostic store layer.** The metadata layer was reorganized behind a
  per-domain store contract with canonical sentinel errors (`ErrNotFound` /
  `ErrConflict`) and a `WithTx` transaction abstraction; SQLite and Postgres are
  symmetric implementations, validated by a shared conformance suite that runs
  against both in CI. `internal/sqlite` moved under `internal/store/sqlite`.
- **Upgraded to Go 1.26**, with hot-path optimizations and idiom modernization.
- **Anyone can create collections.** The old team-admin gate is dropped;
  per-collection roles (`owner` / `editor` / `member`) are the authority.
- **Collection member roster is owner-only**: previously visible to any
  team-admin who could list users; now enforced server-side.

### Fixed
- **Inline 403s no longer bounce to a full-page Forbidden view**: an access
  error on an inline action (toggle, save, delete) shows a toast and stays put;
  page-level access is still enforced by the router.
- **Dead toggles across the app work again**: Switch/Checkbox controls were
  bound to `:checked`/`@update:checked`, but the reka-ui primitives only expose
  `model-value`, so the admin Active toggle, alert enable/disable, source
  TLS/auth switches, the column selector, and variable multi-selects silently
  no-op'd. Rebound to `model-value`.
- **Saved-query resolver no longer panics** on certain resolve paths. It
  recovers and returns a clean error.
- **Saved queries wait for the source schema** before running, so opening one
  no longer races the previously selected source.
- **Save dialog only offers collections you own** (adding an item is owner-only,
  so it no longer saves the query then 403s on the pin), and the item Remove
  button gates on the current collection's ownership.
- **Correct HTTP status codes** for export / query-share access: `404` only on
  not-found, `403` when the recipient has no team access.
- **Escape-aware response byte-budget**: fixes an under-count memory regression
  from the perf pass, plus a cancellable field-value fan-out and identifier
  validation on provisioned source database/table/field names.
- **Provisioned member users get `account_type` set** correctly.
- **Add-query dialog width** no longer overflows its grid; **`?view=all`** is
  preserved on the Library route.
- **Frontend typecheck is green again and re-enabled in CI**: deduped
  `@internationalized/date` (reka-ui date-picker type drift) and cleared the
  assorted `vue-tsc` issues that had accumulated behind a disabled check.

### Breaking changes
- **Library URL consolidation.** `/logs/saved`, `/logs/collections`, and
  `/logs/collections/:id` collapse into a single `/logs/library` with **no
  redirects** from the old paths. `/logs/saved/:queryId` is kept as the
  canonical share / explorer-hydration link. Update bookmarked or documented
  old collection URLs.
- **Collection creation is no longer team-admin-gated**: any authenticated
  user can create a collection.

### Migration notes
| Backend | Migration | What it does |
|---------|-----------|-------------|
| SQLite | 000024 | Rebuilds the `collection_members` role CHECK to `owner \| editor \| member` (adds the collection **editor** role). Existing rows preserved. Applied automatically on upgrade from 1.6.1; no other new SQLite migrations. |
| Postgres | 000001_init | Fresh Postgres backends create the full schema in a single advisory-lock-guarded init migration. |

### Internal
- Backend-parity end-to-end suite (agent-browser) covering login, sources,
  query, field values, the time-range picker, histogram, collections, and admin.
- Dead-code sweep, a dev Postgres 17 service, and Postgres CI (service +
  sqlc-drift + golangci-lint to zero across the module).

### Upgrading
Drop-in for existing SQLite deployments; no config changes required (one small
SQLite migration, `000024`, applies automatically). To adopt Postgres for HA,
read the [Database Backends & HA guide](https://logchef.app/operations/database-backends/)
first. Note the current caveat that alert evaluation must run on **exactly one**
replica until leader election lands.

## [CLI v0.2.1] - 2026-07-21

Patch release for the Logchef CLI.

### Added
- **Startup banner.** Running `logchef` in an interactive terminal shows the
  current version and a branded banner. It can be disabled in config, with an
  environment variable, in CI, or with `--quiet`.
- **Update notification.** Interactive commands check for a newer stable CLI
  release and show an unobtrusive update notice. The check is cached and can be
  disabled in config, with an environment variable, in CI, or with `--quiet`.

### Fixed
- **Brand color.** The startup banner uses the Logchef blue.
- **Release builds package the bundled skill correctly** across supported target
  platforms.

## [CLI v0.2.0] - 2026-07-20

Logchef CLI 0.2.0 is the VictoriaLogs release: `query`, `sql`, `find`, and
`tail` all work against VictoriaLogs sources, and `tail` follows both backends
over a native SSE stream (with a `--poll` fallback) instead of the old polling
loop. It also adds a batch of inspection and setup commands — `explain`,
`fields`, `histogram`, `open`, `doctor`, `skills`, and `completions` — plus a
global `--quiet`, syntax-highlighted generated queries, and actionable error
hints.

### Added
- **`explain` command**: Print the generated ClickHouse SQL / VictoriaLogs
  LogsQL for a LogchefQL query without executing it. Syntax-highlighted.
- **`fields` command**: Discover fields on a source and their top values, for
  building a query without opening the explorer.
- **`histogram` command**: Counts-over-time buckets rendered as a terminal bar
  chart. Works against both ClickHouse and VictoriaLogs sources.
- **`open` command**: Open the current query in the web explorer. Accepts a
  relative `--since` or an absolute `--from` / `--to`, `--sql` for a native
  query, and `--print` to emit the URL instead of launching a browser.
- **`doctor` command**: Diagnose your setup — config, auth, server
  reachability, version compatibility, and resolved defaults — with fix hints
  for each failing check. `--json` for machine-readable output.
- **`skills` command**: Serve the bundled, version-matched CLI skill for AI
  agents: `logchef skills get core [--full]`.
- **`completions` command**: Generate shell completions for bash, zsh, fish,
  and powershell.
- **Native SSE `tail`**: `tail` follows both ClickHouse and VictoriaLogs sources
  over a server-sent-events stream, replacing the old bounded-polling loop. Use
  `--poll` to fall back to polling.
- **Global `--quiet` / `-q`**: Suppress progress and diagnostic output on any
  command for clean scripting.

### Changed
- **VictoriaLogs parity**: `query`, `sql`, `find`, and `tail` now work against
  VictoriaLogs sources, not just ClickHouse. `sql --since` / `--from` / `--to`
  time injection and `query --dry-run` are fixed for VictoriaLogs.
- **Syntax-highlighted generated queries**: `explain` and the `--show-sql`
  trace on `query` / `sql` are syntax-highlighted on a TTY.
- **Actionable error hints**: Command failures now suggest the likely fix
  (wrong source, missing auth, unsupported capability) instead of just
  surfacing the raw server error.

## [CLI v0.1.6] - 2026-05-20

Logchef CLI 0.1.6 ships four new subcommands (`saved-queries`, `find`, `tail`,
`whoami`, `auth current`), full time-range injection on raw SQL, agent-friendly
output formats (`msg`, `json-flat`), a symmetric `--explain` / `--dry-run`
split across `query` and `sql`, and TTY-aware highlighting so pipes don't need
`--no-highlight`. Requires Logchef server v1.6.1+ for the saved-queries
resolve endpoint and ClickHouse column descriptions.

### Added
- **`saved-queries` command**: List saved queries and run one by name,
  numeric ID, or pasted explorer URL, with `--limit`, `--var`, and
  `--output` overrides.
- **`find` command**: Discover sources with recent matches for a service,
  job, host, or message pattern. For each matched source, fires a small
  per-column sample query: label-shaped columns (service/host/job_name) get
  the top 3 values with counts; free-form text columns (msg) get a single
  truncated sample row. Suppress with `--no-samples`. Per-source query
  timeout defaults to 30s. Sources that error out (permissions, schema
  fetch, query failure) are skipped and counted; rerun with `--debug` for
  per-source diagnostics.
- **`tail` command**: Follow matching LogchefQL rows with bounded polling
  and `text`, `jsonl`, or `msg` output. Dedup is stable across column-order
  changes between polls; when a poll returns at `--limit` a one-shot warning
  hints to raise `--limit` or shrink `--interval`.
- **`whoami` command**: Print the authenticated user and accessible teams.
- **`auth current` subcommand**: Offline command that prints the active
  context, server URL, and token source (env vs config) without hitting the
  network. When the token comes from saved config, also prints the expiry
  timestamp. Useful for "is my `LOGCHEF_AUTH_TOKEN` even set?" diagnostics
  before any API call.
- **SQL time flags**: `logchef sql` now accepts `--since`, `--from`, and
  `--to`. The predicate is injected before the first top-level
  `GROUP BY` / `ORDER BY` / `LIMIT` / `HAVING` / `SETTINGS` / `FORMAT`; the
  scanner skips string literals, quoted identifiers, comments, and
  parenthesized subqueries, so `WHERE`/`LIMIT` inside literals or nested
  selects no longer confuses injection. Use `__START__` / `__END__`
  placeholders for full control (e.g. CTEs).
- **`--explain` / `--show-sql` alias on `sql`**: `--explain` is now an alias
  of `--show-sql` on both `query` and `sql`. Both print
  `Generated SQL: <sql>` to stderr and continue executing, so the trace
  coexists cleanly with `--output jsonl | jq` pipes. On `sql`, the printed
  SQL includes any `--since` / `--from` / `--to` injection.
- **`--dry-run` on `query` and `sql`**: Prints the resolved SQL to stdout
  (no prefix, pipes cleanly) and exits without keeping results.
  `query --dry-run` still calls the server once for LogchefQL translation;
  `sql --dry-run` is fully offline.
- **`--output msg` mode**: `query`, `sql`, `collections`, and
  `saved-queries` can print message text only, one row per line. Falls back
  to the first selected column when `msg` isn't projected.
- **`--output json-flat` mode**: `query`, `sql`, `collections`, and
  `saved-queries` can hoist JSON-shaped `msg` fields to top-level JSON rows.
- **`LOGCHEF_DEFAULT_TEAM` / `LOGCHEF_DEFAULT_SOURCE` env vars**: Supply
  stateless defaults when `--team` / `--source` are omitted. Precedence:
  flag > env > saved config.
- **Schema column descriptions**: `schema --output text` shows an extra
  DESCRIPTION column when the source's ClickHouse columns have comments;
  `schema --output json` includes them inline.

### Changed
- **Auto-disables ANSI highlighting on non-TTY output**: All five subcommands
  (`query`, `sql`, `collections`, `saved-queries`, `tail`) skip highlighting
  when stdout is piped, so `... | jq` and `... > file` produce clean output
  without `--no-highlight`. The flag still works as an explicit override.

### Internal
- Shared `session` module extracts `ResolvedContext` + auth check across the
  nine subcommands (~250 LOC dedup).

## [1.6.1] - 2026-05-20

Patch release. Introduces **Service accounts** (non-login principals that
own scoped API tokens) and reworks the API-token surface so every token
carries an explicit scope list enforced by middleware. Also surfaces
ClickHouse column comments through the schema API for the Logchef CLI v0.1.6
to consume.

### Added
- **Service accounts**: Non-login principals you can add to teams and own
  API tokens. Created from **Administration → Service Tokens**. Cannot
  authenticate via OIDC or CLI exchange.
- **Scoped API tokens**: Tokens now carry an explicit scope list
  (`logs:read`, `alerts:write`, ...). New `requireTokenScope` middleware
  enforces them on every route. Presets in the UI: Read-only, Logs viewer,
  Logs analyst, Alerts manager, Source admin, Full access. Active preset is
  highlighted while the selection matches.
- **Account-type toggle in Add Team Member dialog**: Switch between Human
  user and Service account; the dropdown filters to the selected type and
  shows `full_name` with email as a subtitle.
- **Service account badge** in team member tables, with a bot icon, so
  automation principals are visually distinct from humans.
- **Team chips and "Manage teams" button** on each service account card.
  Surfaces zero-team state ("token reaches no source") and lets you add or
  remove team memberships without leaving the page.
- **New admin endpoints**:
  - `GET/POST/DELETE /admin/service-accounts`
  - `GET/POST/DELETE /admin/service-accounts/:id/tokens`
  - `GET/POST/DELETE /admin/service-accounts/:id/teams`
- **Schema column descriptions**: The schema API now surfaces ClickHouse
  column comments as an optional `description` field. Consumed by Logchef
  CLI v0.1.6's `schema` command.

### Changed
- **`UserProfile` "Create API Token" dialog defaults to the Read-only preset.**
  Previously defaulted to Full access (`*`), which made every checkbox appear
  disabled-but-checked and gave no choice unless the user manually clicked
  away.
- **Read-only preset includes every `:read` scope.** Now covers
  `tokens:read`, `users:read`, and `settings:read` in addition to the
  resource read scopes. Admin-gated routes still require admin role at the
  auth layer, so the wider scope set only matters for admin-owned tokens.
- **`/admin/users/*` now 404s on service accounts.** Service principals are
  managed through the dedicated `/admin/service-accounts/*` path so admins
  can't accidentally promote a service account to admin via the human-user
  CRUD path.

### Fixed
- **`TokenScopePicker` checkboxes are now interactive.** The component was
  binding to `:checked` / `@update:checked`, but the shadcn-vue Checkbox
  forwards reka-ui's `CheckboxRootProps`, which uses `model-value` /
  `update:model-value`. The bug was hidden behind the old Full-access
  default; switching the default surfaced it.
- **Token creation rejects empty scopes (HTTP 400).** Previously, a request
  with no scopes silently defaulted to `["*"]`, minting a god-token.
- **Corrupt or empty stored scopes fail closed.** A row with malformed JSON
  in `api_tokens.scopes` now grants no access instead of `*`.

### Migration notes
| Migration | What it does |
|-----------|-------------|
| 000023 | Adds `users.account_type` (`human`/`service`) and `api_tokens.scopes` (JSON array). Existing users default to `human`; existing tokens default to `["*"]` to preserve behavior. Index on `users(account_type)`. |

## [1.6.0] - 2026-05-13

Logchef 1.6 narrows the **Team** abstraction to access control only and adds
**Collections**: cross-team curation lists for saved queries. The unified
Saved Queries view replaces the old team-scoped collections page with a flat,
searchable table and a collection-picker dropdown. The release also adds a
new **Team Editor** role and restructures the admin URLs for consistency.

### API & URL changes
- **Saved queries are source-scoped, not team-scoped.** `team_queries` is
  rebuilt as `saved_queries(source_id, created_from_team_id, created_by, …)`.
  Visibility: any user with source access via any team. Edit: creator +
  global admin.
- **`/api/v1/saved-queries/:id/resolve`** returns a transient
  `resolved_team_id` computed from the user's access paths; no team
  ownership stored on the query itself.
- **Alerts de-teamed.** New `/api/v1/alerts` route group; `alerts.team_id`
  dropped, `alerts.created_by` added.
- **`query_shares` and `export_jobs` lose `team_id`.**
- **New `/api/v1/collections`**: CRUD for collections + members + items.
- **Collection mutation routes use `requireAnyTeamCollectionMutator`**
  (admin or editor in any team). Team admin-only routes (membership
  management, source linking, `/api/v1/users`) stay strict on
  `requireAnyTeamAdmin`.
- **Admin frontend URLs restructured.** `/management/*` → `/admin/*`,
  `/profile` → `/settings/profile`, `/admin/sources/list` → `/admin/sources`,
  `/admin/sources/edit/:id` → `/admin/sources/:id/edit`. No redirects from
  old paths.
- **Old team-scoped paths return 404.** No shims, no redirects.
- **Frontend URL:** `/logs/saved/:queryId` is the canonical share link.

### Added
- **Collections**: Cross-team curation lists. Personal collection
  auto-created per user ("My Collection"). Shared collections are
  invite-only with `owner` + `member` roles. Items a member can't run
  show with a `runnable: false` flag (lock icon in UI).
- **Unified Saved Queries view**: Single page at `/logs/saved` with a
  collection-picker dropdown (All Queries / My Collection / shared
  collections), inline search, and a Metabase-style flat table.
- **"Add to Collection" drawer**: Per-row action on saved queries.
  Slide-out panel shows all collections as checkboxes for quick
  pin/unpin. Create new collections inline.
- **"Remove from collection" action**: When viewing a specific
  collection, each row's menu gains a destructive remove action.
- **Saved query resolve with `resolved_team_id`**: The `/resolve`
  endpoint deterministically picks the correct team for execution using
  priority: explicit `?team_id` hint → `created_from_team_id` →
  first accessible team fallback.
- **`created_from_team_id`** on saved queries: nullable metadata
  recording which team context the query was saved from. Used as a
  preference hint during resolve; not an ACL gate.
- **Invite members by email**: Collection member invite uses an email
  dropdown (same UX as team member management), not a raw user ID.
- **Shareable saved-query links** with configurable TTL.
- **Backend-streamed result downloads** with synchronous admission
  control (HTTP 429 at capacity).
- **Calendar month/year drill-down** in the date picker.
- **OIDC `skip_email_verified_check`** option.
  ([#85](https://github.com/mr-karan/logchef/issues/85),
  [#86](https://github.com/mr-karan/logchef/pull/86))
- **Native ClickHouse TLS.**
  ([#88](https://github.com/mr-karan/logchef/pull/88))
- **Team Editor role**: new team role between Member and Admin. Editors
  can manage collections (create, rename, invite, pin items) and save
  queries. They cannot invite team members or link sources; those stay
  admin-only. ([#94](https://github.com/mr-karan/logchef/pull/94))
- **Shared UI primitives**: `PageHeader`, `PageSection`, `EmptyState`,
  `LoadingState` under `components/layout/`. Replace the ad-hoc empty/
  loading/header markup across admin and settings pages with one
  consistent visual language.
- **`useTeamPermissions()` composable**: central frontend role-check
  API: `isGlobalAdmin`, `isAnyTeamAdmin`, `isAnyTeamCollectionMutator`,
  `isTeamAdmin(teamId)`, `isTeamCollectionMutator(teamId)`,
  `canSaveQuery`, `canEditSavedQuery(query)`, `canManageCollection(c)`.
- **Tests**: 18 backend cases for the new role helpers (cross-team
  negatives + regression guards that editors stay distinct from admins),
  28 frontend Vitest cases for `useTeamPermissions`.

### Changed
- **Saved Queries view is now the unified entry point.** The old two-page
  layout (separate /logs/saved + /logs/collections list) is replaced by
  a single flat table with the collection picker. `/logs/collections`
  is a standalone management page (create, delete, navigate to detail).
- **Alert notifications** drop `team_id` / `team_name` fields.
  Recipients resolve to users directly.
- **Explore UI polish**: quieter top bar, concrete query placeholders,
  tighter histogram styling, Local|UTC segmented timezone control.
- **Export → Download** rename; backend-streamed pipe is the only path.
- **AI SQL insert** clears saved-query state and switches to SQL mode.
- **Save button** in the query editor is now visible to all team members
  (it was previously gated to admins by mistake; backend always allowed
  it). Edit/delete of a saved query still requires the creator or a
  global admin.
- **Distinct icons** for LogchefQL vs SQL saved queries (`Search` and
  `Database`); the previous near-identical file icons were hard to tell
  apart at small sizes.
- **Admin/settings pages** migrated to the shared `PageHeader` +
  `PageSection` layout. The whole-page Card wrapper pattern is gone.
- **Sidebar links** carry team + source context into Explorer and Alerts
  via a single `resolveTo()` helper.

### Fixed
- **Unbounded query result OOM**: `[query] max_limit` cap (default 100k
  rows). A large unbounded result set previously exhausted the browser
  renderer.
- **Long raw SQL in the URL** no longer trips the HTTP header size limit
  on the server.
- **"No source selected" race**: explorer waits for
  `currentSourceDetails.id === contextStore.sourceId` before executing,
  so newly-selected sources don't run the previous source's query.
- **Stale-request guard** in `sourcesStore.loadSourceDetails`: a fast
  source switch is no longer overwritten by an older in-flight response.
- **Saved query loads wrong source**: resolved query's `source_id` now
  overrides stale URL `?source=` param.
- **Crash-safe export pruner**: interrupted prunes no longer leave
  orphaned download files behind.
- **Translate API errors are surfaced to the editor** instead of failing
  silently.
- **Export download URLs are relative**, so downloads work behind reverse
  proxies that rewrite hostnames.

### Removed
- **Query Folders** (the team-scoped experiment from v1.6.0-dev).
- **Bookmarks** (`is_bookmarked` column): replaced by personal
  collections.
- **`team_id` on saved queries, alerts, query shares, export jobs.**
- Dead frontend code paths (`loadTeamSourceQueries`,
  `createTeamSourceQuery`, `useQueryFoldersStore`, etc.).

### Migration notes (000016 → 000021)
| Migration | What it does |
|-----------|-------------|
| 000016 | Drops `query_folders` + `query_folder_items` |
| 000017 | Rebuilds `team_queries` → `saved_queries`, drops `team_id`, adds `created_by` |
| 000018 | Drops `team_id` from `alerts`, `query_shares`, `export_jobs`; adds `alerts.created_by` |
| 000019 | Creates `collections`, `collection_members`, `collection_items` |
| 000020 | Drops `is_bookmarked`; seeds personal collections; migrates bookmarks to collection items |
| 000021 | Adds `created_from_team_id` to `saved_queries`; backfills from `team_sources` |

### Follow-ups
- `logchef-mcp` (separate repo) needs rewiring to `/api/v1/saved-queries`.
- Provisionable collections out of scope for 1.6.

### Contributors
- [@m0nikasingh](https://github.com/m0nikasingh): OIDC email
  verification skip
  ([#86](https://github.com/mr-karan/logchef/pull/86)), native ClickHouse
  TLS ([#88](https://github.com/mr-karan/logchef/pull/88)), AI SQL
  insert mode fix ([#89](https://github.com/mr-karan/logchef/pull/89))

## [1.5.0] - 2026-04-08

### Added
- **Rich value autocomplete in LogchefQL editor**: After typing `host=`, the editor instantly suggests top field values with occurrence counts (e.g., `cdn.logchef.dev (1.7K)`). Suggestions come from the sidebar's cached field data, so no additional network calls happen during typing. Supports partial matching inside quotes, auto-quoting string values, and proper escaping of special characters.
- **Numeric field values in sidebar**: Fields like `status` (UInt16) and `bytes` (UInt32) now appear as filterable fields and auto-load their top values alongside LowCardinality fields.
- **Shared field values cache**: New Pinia store (`exploreFieldValues`) allows the sidebar and editor to share field value data, eliminating redundant API calls.

### Changed
- **Tailwind CSS v4 migration**: Upgraded from Tailwind v3 to v4 with oklch color system, `@theme` directives, and `@tailwindcss/vite` plugin (replaces PostCSS).
- **shadcn-vue Vega theme**: Switched from new-york to Vega style with Zinc base and Blue accent. Small border radius for a sharper, more technical look.
- **Sidebar defaults to collapsed**: Icon-only mode maximizes screen real estate for log viewing. Expand via rail hover or `Cmd+B`.
- **Theme toggle moved to sidebar footer**: Single-click cycle (Light → Dark → System) instead of buried in dropdown menu.
- **Histogram charts use Unovis**: Migrated from custom chart to Unovis with brush-drag zoom, crosshair tooltips, and stacked bar support.
- **Monaco editor lazy-loaded**: SQL editor loads on demand, reducing initial bundle for LogchefQL-only users.
- **Bolder chart colors**: Blue chart gradient shifted one step darker for better visibility on both light and dark backgrounds.

### Fixed
- **Hyphenated field names work everywhere**: Fields like `user-identifier` are now backtick-quoted in all SQL queries (field values, histograms, group-by). Previously caused `user - identifier` subtraction errors.
- **Validation errors return 400, not 500**: Invalid field names, timezones, and identifiers now return proper HTTP 400 Bad Request with `ValidationError` type instead of 500 Internal Server Error.
- **Histogram tooltip styling**: Fixed broken tooltip background/border after TW4 migration (`hsl(var(--...))` → `var(--...)`).
- **Histogram crosshair null guard**: Added optional chaining (`row?.ts`) to prevent crash when data is empty.
- **Editor line height mismatch**: Fixed LogchefQL editor height calculation (`baseLineHeight: 21` → `20` to match Monaco's `lineHeight`).
- **1-second histogram buckets**: Support for sub-minute bucket intervals in ClickHouse.
- **Brush zoom restored**: Click-to-zoom on histogram bars works alongside brush-drag selection.
- **Grouped histogram string values**: Fixed dereferencing of grouped string values in histogram data.
- **Session cookie handling**: Fixed local dev cookie configuration and team provisioning.
- **Team admin permissions**: Team admins can now manage members on managed (provisioned) teams.
- **Idle connection cleanup**: Added `IdleTimeout` and periodic `QueryTracker` cleanup to prevent connection leaks.
- **Noisy logs reduced**: Session management logs downgraded to DEBUG; structured slog source shortened to `file:line`.
- **Cursor pointer restored**: Added `cursor-pointer` base rule for all interactive elements (TW4 preflight removed it).

## [1.4.1] - 2026-04-02

Maintenance release on top of v1.4.0.

### Added
- **Canonical request logging**: Every API request emits a structured log
  line with the method, path, status, latency, user, and team. Companion
  activity log tracks user-visible state changes for audit.

### Changed
- **Product name standardized to "Logchef"**: Replaced lingering "LogChef"
  casing across the UI, docs, and log lines.
- **Session management logs dropped from INFO to DEBUG.** Only `user.login`
  stays at INFO; the rest is audit-grade noise that doesn't belong in the
  default log stream.
- **`slog` source field flattened to `file:line`.** Easier to grep, fewer
  bytes per line.

### Fixed
- **Team admins can manage members on provisioned (managed) teams**:
  Previously the managed flag locked them out of all membership edits.
- **Idle ClickHouse connection cleanup**: Added `IdleTimeout` and a periodic
  `QueryTracker` sweep so leaked connections don't accumulate.
- **Provisioning docs moved into the sidebar** with a clearer "Getting
  started" sub-section so first-time admins actually find them.

## [1.4.0] - 2026-03-30

### Added
- **Declarative provisioning**: Define teams, sources, and access control in a TOML config file for GitOps-style management. Resources declared in config are tagged "managed" and fully controlled by config; UI-created resources are left alone. Supports dry-run mode, separate `provisioning.toml` file, and an admin export endpoint (`GET /admin/provisioning/export`). API rejects mutations on managed resources.
- **All Teams collections view**: Browse saved queries across all your teams from a single page. New "All Teams" option in the team dropdown on the Collections page shows queries with Team and Source columns.
- **SQL input validation**: Timezone, field name, and group-by inputs are now validated before SQL interpolation, preventing injection attacks on ClickHouse queries.

### Changed
- **Auth returns 401 for expired sessions**: Backend now returns HTTP 401 (not 403) for authentication failures, so the frontend correctly redirects to login instead of showing a Forbidden page.
- **Parallel source health checks**: Admin source listing now pings all sources concurrently instead of serially, reducing page load time proportional to source count.
- **OIDC audience validation enabled**: ID token verifier now validates the audience claim to prevent token confusion attacks.

### Fixed
- **Query cancellation works end-to-end**: LogchefQL queries now use a proper cancellable context (was no-op). Frontend preserves the query ID during cancellation so backend `KILL QUERY` can execute.
- **SQL mode no longer rewrites user queries**: Time range and limit changes no longer silently modify raw SQL in SQL mode, respecting the user's query as written.
- **Histogram timestamp detection**: The timestamp field check now inspects only the SELECT clause instead of the full query, preventing false positives when the field appears in WHERE/ORDER BY.
- **No duplicate query on page load**: The auto-execute watcher now skips if URL state initialization already triggered a query.
- **Post-login redirect preserved**: The requested page is now stored in a cookie through the OIDC round-trip, so users return to their original page after login.
- **Calendar highlights today**: Date picker calendar now opens focused on today's date with default times (00:00:00 for From, 23:59:59 for To).
- **Bookmark index covers sort**: New migration adds `updated_at` to the bookmark index for efficient sorted queries.
- **Frontend type errors fixed**: Resolved 3 pre-existing TypeScript errors in SourceSparkline, TeamsList, and SourceStats.
- **QueryEditor decomposed**: Extracted AiSqlDialog, VariableConfigSheet, and VariablesPanel into focused components (2645→1839 lines).
- **Context store migrated**: Converted from Options API to Composition API setup function for consistency.
- **QueryEditor props typed**: Replaced runtime prop definitions with TypeScript interface.

## [CLI v0.1.5] - 2026-05-19

### Added
- **CSV export & streaming SQL**: New `--output csv` and `--stream` flags on
  `logchef sql`. Stream large result sets directly without timing out, or
  pipe them to a CSV file.
- **v1.6.0 API compatibility**: CLI works with v1.6's de-teamed collections
  API. Saved queries resolve from your team membership automatically.

### Changed
- **Product name standardized**: "LogChef" → "Logchef" across all CLI help
  text, prompts, and the OIDC auth landing page.

## [CLI v0.1.4] - 2026-02-05

### Added
- **CLI `teams` command**: List teams available to your account.
- **CLI `sources` command**: List sources for a team with IDs and `database.table` references.
- **CLI `schema` command**: Show columns and types for a source without running SQL.

### Changed
- CLI errors for missing team/source now suggest `logchef teams` and `logchef sources --team <team>`.

## [1.3.0] - 2026-02-05

### Added
- **Configurable query result limit**: New `[query]` config section with `max_limit` setting (default: 1,000,000 rows). Allows admins to increase export limits based on infrastructure capacity. Frontend dropdown now shows options up to 1M rows.
- **User preferences persistence**: Theme, timezone, display mode, and fields panel state now persist across sessions. Preferences sync automatically and load on login.
- **Team admins can manage their teams**: Team admins now have access to team settings and member management without requiring global admin privileges.
- **Source editing and duplication**: Edit existing source configurations and duplicate sources for quick setup of similar data sources.

### Changed
- Query limit options now dynamically loaded from server config instead of hardcoded values.
- SQL editor now has max height (300px) with scrollbar for lengthy queries.

### Fixed
- Histogram now auto-refreshes when changing Group By column selection.
- Time icon in date picker now visible in dark mode.
- Date picker Now button auto-applies and fixes initial date format issues.
- JSON strings embedded in log fields now auto-parse for better readability.
- Table auto-resizes when filter sidebar closes.

## [1.2.2] - 2026-01-27

Maintenance release on top of v1.2.1. Bundles the CLI v0.1.3 bump.

### Changed
- **`versionString` linker flag now reaches the UI sidebar**, so the version
  badge matches the running binary instead of falling back to `unknown`.
- **Alertmanager UI settings removed**: Obsolete after the SMTP / webhook
  alert delivery work in v1.2.0.

### Fixed
- **Migration description for the TLS setting** was misleading; corrected.
- **Changelog template syntax** is now escaped so `{{ ... }}` examples render
  literally.

## [CLI v0.1.3] - 2026-01-27

### Added
- **`--timeout` flag on `query`**: Override the server-side query timeout
  from the CLI.
- **Timezone auto-detection on `auth`**: `logchef auth` now records your
  local IANA timezone in the saved context so subsequent queries use it by
  default. Config gained a `version` field so future schema changes can
  migrate.
- **Pre-built binary install docs**: `docs/integration/cli` now lists
  download URLs for Linux x86_64/aarch64, macOS x86_64/aarch64, and Windows.

### Fixed
- **LogchefQL prompt example** in the interactive mode used outdated syntax
  (`level=error` without quotes). Corrected to `level="error"`.

## [1.2.1] - 2026-01-21

### Fixed
- **Explore history URL hydration**: Fixed issue where browser history navigation could fail to restore query state correctly.

## [CLI v0.1.2] - 2026-01-21

### Added
- **CLI `collections` command**: List and run saved queries from the command line
  - `logchef collections` lists all saved queries for a team/source
  - `logchef collections run <id>` executes a saved query with all output formats
  - Supports filtering by bookmarked queries with `--bookmarked`
- **CLI interactive mode**: Run `query` or `sql` without arguments for guided prompts
  - Interactive team and source selection with arrow-key navigation
  - Proper line editing with history support via `inquire` crate
  - Auth command now uses `inquire` for server URL input with defaults
- **Copy CLI command button**: Click terminal icon in explore toolbar to copy equivalent CLI command
  - Generates `logchef query` or `logchef sql` command matching current query
  - Includes time range, limit, and timeout parameters

## [CLI v0.1.1] - 2026-01-21

### Added
- **CLI `sql` command**: Execute raw ClickHouse SQL queries directly from the terminal
  - Full SQL control including time filters, aggregations, joins, and CTEs
  - Read SQL from stdin with `-` for complex multi-line queries
  - Same output formats as `query`: text, json, jsonl, table

## [1.2.0] - 2026-01-21

### Added
- **Rust CLI**: New cross-platform command-line interface written in Rust
  - `logchef auth`: Browser-based OIDC authentication with PKCE flow
  - `logchef query`: Execute LogchefQL queries with syntax highlighting (powered by [tailspin](https://github.com/bensadeh/tailspin))
  - `logchef config`: Manage CLI configuration and multiple server contexts
  - `logchef query --no-timestamp`: Hide timestamps in text output for cleaner exports
  - Multi-context support for managing dev/staging/prod instances (kubectl-style)
  - Configurable keywords and regex patterns for log highlighting
  - Configuration stored at `~/.config/logchef/logchef.json`
- **CLI OIDC config**: `oidc.cli_client_id` added to `config.toml` and docs for browser-based CLI auth
- **CLI Token Exchange API**: `POST /api/v1/cli/token` endpoint for CLI authentication
- **CLI OIDC Discovery**: `/api/v1/meta` now includes `oidc_issuer` and `cli_client_id` for CLI auth flow
- **Multi-select variables**: Select multiple values that expand to `IN (...)` clauses in SQL.
- **SQL optional clauses** (`[[ ... ]]`): Wrap variable clauses to auto-remove when value is empty.
- **Variable widget configuration**: Configure variables as text inputs, dropdowns, or multi-selects with default values.
- **Collections "All Sources" view**: Browse saved queries across all sources in one place.
- **Alert delivery via SMTP and webhooks**: Send notifications directly without Alertmanager.
- Saved query name shown in browser tab title.
- Smart LIMIT handling in SQL mode.
- Support for CTEs, JOINs, and subqueries with template variables.

### Changed
- Saved queries persist variable widget configuration and defaults.
- Relative time range refreshes before each query execution.
- Reduced log noise and redacted session IDs for security.

### Fixed
- **SQLite SQLITE_BUSY errors**: Implemented dual-connection pattern (read pool + single write connection) to eliminate database lock contention under concurrent API requests.
- Saved query updates use the current editor content.
- Alert timestamps use ISO8601 UTC formatting for last triggered.
- Alert relative time formatting edge cases.
- Variable date display uses consistent YYYY-MM-DD format.
- Template variables validated and sent consistently to backend.
- Canceled requests on page reload no longer show error toasts.
- Collections race condition causing empty list on initial load.
- Y-scroll bar eliminated on explorer main content area.
- Variable datetime-local format accepts values without seconds.

### Removed
- Legacy Go CLI (`cmd/logchef/`, `internal/cli/`): replaced by Rust CLI.
- `config.sample.toml`: superseded by the fully commented `config.toml`.

## [1.1.0] - 2025-12-29

### Added
- **Bookmark Favorite Queries** - Star saved queries for quick access ([#60](https://github.com/mr-karan/logchef/pull/60))
  - Bookmarked queries appear at top of collections dropdown
  - Copy shareable URL for any saved query
  - Direct link format: `/logs/collection/:teamId/:sourceId/:collectionId`

### Changed
- **LogchefQL Parser Rewrite** - Replaced hand-written tokenizer with grammar-based parser using [participle](https://github.com/alecthomas/participle)
  - Better error messages with position-aware diagnostics
  - More maintainable and extensible grammar definitions
  - Improved query type detection (LogchefQL vs SQL)
- **Frontend Tooling Migration** - Switched from pnpm + Vite to Bun + rolldown-vite
  - Build time: ~2.3s (was >55s)
  - Dev server start: ~1s (was ~3s)
  - Install time: ~8s (was ~25s)
- **Frontend State Management** - Refactored stores and composables
  - Centralized URL state synchronization
  - Cleaner explore store with better state transitions
  - Improved context and teams store initialization

### Fixed
- Proper context propagation throughout backend (contextcheck compliance)
- Reduced cyclomatic complexity in high-complexity functions
- **Saved Query Navigation** - Switching between saved queries no longer shows stale content
- **Saved Query Validation** - Backend now accepts relative-only time ranges (was: "absolute start time must be positive")
- **Cross-Page Context** - Team/source selection preserved when navigating between Explorer, Collections, and Alerts
- **Sidebar Navigation** - Links now include full context params (team + source)

### Contributors
- [@rhnvrm](https://github.com/rhnvrm) - Bookmark favorite queries feature ([#60](https://github.com/mr-karan/logchef/pull/60))

## [1.0.0] - 2025-12-22

The 1.0 release marks Logchef as production-ready. Eight months of development brought alerting, a proper backend query language, field exploration, and many UX improvements.

### Highlights

- **Alerting system** - SQL-based alerts with notification delivery
- **LogchefQL Backend Parser** - Full parsing, validation, and type-aware SQL generation in Go
- **Field Values Sidebar** - Kibana-style field exploration with click-to-filter
- **Query Cancellation** - Cancel long-running queries in ClickHouse, not just the UI

### Added
- **Field Values Sidebar** - Kibana-inspired field exploration panel
  - Shows top 10 unique values for `LowCardinality`, `Enum`, and `String` columns with occurrence counts
  - Click any value to add it as a filter (`field="value"`) or exclude it (`field!="value"`)
  - Auto-expands fields with ≤6 distinct values for quick access
  - Respects time range and active LogchefQL query filters
  - **Progressive per-field loading** - values load in parallel (max 4 concurrent) with per-field status
  - **Hybrid loading strategy** - LowCardinality/Enum fields auto-load, String fields require click
  - Per-field error handling with retry button
- **Backend LogchefQL parser** (`internal/logchefql/`) - full parsing, validation, and SQL generation in Go
  - Pipe operator (`|`) for custom SELECT clauses: `namespace="prod" | namespace msg.level`
  - Dot notation for nested JSON: `log_attributes.user.name = "john"`
  - Quoted field syntax for dotted keys: `log_attributes."http.status_code" >= 500`
  - Type-aware SQL for Map, JSON, and String columns
- LogchefQL API endpoints: `/logchefql/translate`, `/logchefql/validate`, `/logchefql/query`
- Field value exploration endpoints: `/fields/values`, `/fields/:fieldName/values`
- **Query cancellation** - Cancel button or `Esc` key cancels the query in ClickHouse
- Build commands: `just build-ui-analyze` for bundle analysis, `just clean-all` for deep clean
- Double-click column header resizer to auto-fit column width

### Changed
- **Breaking:** LogchefQL parsing moved from frontend to backend
- **Architecture:** Backend is now the single source of truth for SQL generation
  - Queries execute via `/logchefql/query` - backend builds and executes full SQL
  - "View as SQL" shows actual executed SQL from backend
  - Mode switching (LogchefQL → SQL) fetches SQL from `/logchefql/translate`
- LogchefQL validation uses backend API with debounced calls
- Field values API accepts `logchefql` param instead of `conditions`
- Pipe operator includes timestamp field in SELECT for proper ordering
- **Data table UX improvements:**
  - Compact rows for better log density
  - Expand/collapse chevron on each row
  - Click-to-copy cells with visual feedback
  - Cell action buttons in floating overlay
  - Unrestricted column resizing

### Fixed
- Histogram queries work with MATERIALIZED timestamp columns ([#59](https://github.com/mr-karan/logchef/discussions/59))
- Surrounding logs (context modal) works with MATERIALIZED timestamp columns
- Field sidebar excludes complex types (Map, Array, Tuple, JSON)
- Field values queries have 15s timeout to prevent query pileup
- Export in compact mode no longer returns undefined values
- Alerts create redirect and dark mode AI input styling

### Removed
- Frontend LogchefQL parser - replaced by backend implementation

## [0.6.0] - 2025-12-04

### Added
- **Alerting System** - SQL-based alerting with notification delivery
  - Create alerts using LogchefQL or SQL queries
  - Configure thresholds, frequency, and severity
  - Route alerts to Slack, PagerDuty, email via webhooks and SMTP
  - Alert history with execution logs
  - Dedicated alert detail page with edit and history tabs
- **Admin Settings UI** - Runtime configuration management via web interface
  - Manage alerts, AI, authentication, and server settings
  - Settings stored in database, override config.toml at runtime
  - Config-to-database seeding on first boot
- Duplicate source feature for quick configuration copying
- Keyboard typeahead navigation in team member and source dropdowns
- Alert history retention limit enforcement
- `config.sample.toml` showing minimal essential configuration

### Changed
- Runtime configuration now loaded from database, overriding config.toml for non-essential settings
- Simplified `config.sample.toml` to show only bootstrap essentials (server, sqlite, oidc, auth, logging)
- AI base_url now defaults to standard OpenAI API endpoint (`https://api.openai.com/v1`)
- Redesigned alerts list UI for better readability
- Simplified alerts by removing `query_type` and `lookback_seconds` fields

### Fixed
- Database settings now actually used at runtime (LoadRuntimeConfig integration)
- Active tab persistence when saving settings (no longer jumps to Alerts tab)
- Number input values properly converted to strings before API submission
- Acronyms (URL, API, AI, TLS, ID) now properly formatted in settings UI
- Alert `delivery_failed` flag cleared after successful retry
- Available users and sources now sorted alphabetically in team dialogs
- Null check added for test query warnings in AlertForm
- Frontend context and source loading logic improvements
- Duplicate `updateCustomFields` method removed from monaco-adapter

### Removed
- Rooms feature (refactored out)

## [0.5.0] - 2025-10-03

### Added
- **LogchefQL Query Language Improvements**
  - Pipe operator (`|`) for custom SELECT fields: `namespace="prod" | namespace msg.level`
  - Dot notation for nested JSON fields: `log_attributes.user.name = "john"`
  - Quoted field support for dotted keys: `log_attributes."user.name" = "alice"`
  - Type-aware SQL generation for Map, JSON, and String columns
- **Query History** - localStorage-based history per team-source, shows last 10 executed queries
- **Enhanced Source Stats** - Table schema info with column types, TTL expressions, sort keys, primary key display
- **Structured Error Handling** - Position-aware error reporting with line/column info, user-friendly messages
- Phase 2 P0 safety improvements for LogchefQL

### Fixed
- Preserve quoted literals and harden numeric coercion to avoid precision loss
- BigInt checks for safe integer range

## [0.4.0] - 2025-08-12

### Added
- **Query Variables** - Use `{{variable_name}}` in LogchefQL or SQL, input fields appear for each variable
- **Prometheus Metrics** - Comprehensive metrics with meaningful labels for monitoring
- **Grafana Dashboard** - Pre-built dashboard for Logchef monitoring
- **Compact Log Viewer** - Terminal-style compact view for log exploration
- Enhanced AI SQL Assistant with current query context
- Histogram toggle in UI
- Tooltips on theme switchers

### Changed
- Refactored table controls for consistent UI across viewing modes
- Refactored team/source context management for better robustness
- Simplified histogram generation with LogchefQL-only rule
- Replaced toast component with Sonner
- Centralized route↔store sync

### Fixed
- Query cancellation improvements
- Team switching race conditions and 403 errors
- Saved queries load when team sources aren't fully loaded yet
- Collections navigation route in SavedQueriesDropdown
- Handle Logchef QL variables properly in query translation
- Vue warnings in QueryEditor component
- Docker compose missing API token config

### Contributors
- [@songxuanqing](https://github.com/songxuanqing) - Query variables feature ([#9](https://github.com/mr-karan/logchef/issues/9))

## [0.3.0] - 2025-06-13

### Added
- **MCP Server Integration** - Model Context Protocol server for AI assistant integration
- MCP server documentation

## [0.2.2] - 2025-06-12

### Added
- **AI SQL Assistant** - Natural language to SQL query generation using OpenAI-compatible APIs
- **API Token Authentication** - Programmatic access via API tokens
- Query timeout settings and version info display
- TeamEditor role for saving queries to collections
- Logchef logo and credits

### Changed
- AI assistant includes current query context for better suggestions
- Updated quickstart instructions with specific release version

### Fixed
- Stale histogram data and empty table on source switch
- Panic when timestamp not in SELECT clause
- Query editor content updates on query_id change with KeepAlive

### Contributors
- [@vedang](https://github.com/vedang) - Placeholder text improvements
- [@r--w](https://github.com/r--w) - Documentation link fix
- [@gowthamgts](https://github.com/gowthamgts) - Quickstart link fix

## [0.2.0] - 2025-04-27

Initial public release.

### Added
- **Log Explorer** - Interactive log exploration with filtering and search
- **LogchefQL** - Custom query language for log filtering
- **SQL Mode** - Full ClickHouse SQL support for advanced queries
- **Saved Queries** - Save and share queries within teams
- **Team Management** - Multi-tenant access with RBAC
- **Source Management** - Configure multiple ClickHouse data sources
- **Histogram Visualization** - Time-based log distribution charts
- **Monaco Editor** - Syntax highlighting and autocompletion
- **OIDC Authentication** - Single sign-on support
- **Dark/Light Theme** - User preference support
- **Docker Deployment** - Docker Compose setup for quick start

### Infrastructure
- Single binary deployment
- SQLite for metadata storage
- ClickHouse for log storage
- Embedded web UI
- Prometheus metrics endpoint

[Unreleased]: https://github.com/mr-karan/logchef/compare/v2.11.0...HEAD
[2.11.0]: https://github.com/mr-karan/logchef/compare/v2.10.0...v2.11.0
[2.10.0]: https://github.com/mr-karan/logchef/compare/v2.9.0...v2.10.0
[2.9.0]: https://github.com/mr-karan/logchef/compare/v2.8.3...v2.9.0
[2.8.3]: https://github.com/mr-karan/logchef/compare/v2.8.2...v2.8.3
[2.8.2]: https://github.com/mr-karan/logchef/compare/v2.8.1...v2.8.2
[2.8.1]: https://github.com/mr-karan/logchef/compare/v2.8.0...v2.8.1
[2.8.0]: https://github.com/mr-karan/logchef/compare/v2.7.0...v2.8.0
[2.7.0]: https://github.com/mr-karan/logchef/compare/v2.6.1...v2.7.0
[2.6.1]: https://github.com/mr-karan/logchef/compare/v2.6.0...v2.6.1
[2.6.0]: https://github.com/mr-karan/logchef/compare/v2.5.0...v2.6.0
[2.5.0]: https://github.com/mr-karan/logchef/compare/v2.4.0...v2.5.0
[2.4.0]: https://github.com/mr-karan/logchef/compare/v2.3.2...v2.4.0
[2.3.2]: https://github.com/mr-karan/logchef/compare/v2.3.1...v2.3.2
[2.3.1]: https://github.com/mr-karan/logchef/compare/v2.3.0...v2.3.1
[2.3.0]: https://github.com/mr-karan/logchef/compare/v2.2.0...v2.3.0
[2.2.0]: https://github.com/mr-karan/logchef/compare/v2.1.0...v2.2.0
[2.1.0]: https://github.com/mr-karan/logchef/compare/v2.0.2...v2.1.0
[2.0.2]: https://github.com/mr-karan/logchef/compare/v2.0.1...v2.0.2
[2.0.1]: https://github.com/mr-karan/logchef/compare/v2.0.0...v2.0.1
[2.0.0]: https://github.com/mr-karan/logchef/compare/v1.7.0...v2.0.0
[1.7.0]: https://github.com/mr-karan/logchef/compare/v1.6.1...v1.7.0
[1.6.1]: https://github.com/mr-karan/logchef/compare/v1.6.0...v1.6.1
[1.6.0]: https://github.com/mr-karan/logchef/compare/v1.5.0...v1.6.0
[1.5.0]: https://github.com/mr-karan/logchef/compare/v1.4.1...v1.5.0
[1.4.1]: https://github.com/mr-karan/logchef/compare/v1.4.0...v1.4.1
[1.4.0]: https://github.com/mr-karan/logchef/compare/v1.3.0...v1.4.0
[1.3.0]: https://github.com/mr-karan/logchef/compare/v1.2.2...v1.3.0
[1.2.2]: https://github.com/mr-karan/logchef/compare/v1.2.1...v1.2.2
[1.2.1]: https://github.com/mr-karan/logchef/compare/v1.2.0...v1.2.1
[1.2.0]: https://github.com/mr-karan/logchef/compare/v1.1.0...v1.2.0
[1.1.0]: https://github.com/mr-karan/logchef/compare/v1.0.0...v1.1.0
[1.0.0]: https://github.com/mr-karan/logchef/compare/v0.6.0...v1.0.0
[0.6.0]: https://github.com/mr-karan/logchef/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/mr-karan/logchef/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/mr-karan/logchef/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/mr-karan/logchef/compare/v0.2.2...v0.3.0
[0.2.2]: https://github.com/mr-karan/logchef/compare/v0.2.0...v0.2.2
[0.2.0]: https://github.com/mr-karan/logchef/releases/tag/v0.2.0
