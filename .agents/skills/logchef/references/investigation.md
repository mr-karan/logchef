# Investigation playbook

The discipline: **discover before you query, aggregate before you sample, widen
the window last.** Reuse output you already have instead of re-running. This
keeps scans (and tokens) small and answers stable.

## The loop

1. **Orient** — which source, which backend, which columns.
2. **Quantify** — counts / histogram over a modest window. Don't pull rows yet.
3. **Narrow** — add a field filter; re-quantify.
4. **Sample small** — read ~10 rows.
5. **Pivot** — follow a trace/request id across services.
6. **Widen** — expand the time range only once counts are bounded.

## Step 0 — find the source (when you don't know it)

```bash
logchef find 'payment-api' -s 24h        # which sources mention this? (+ sample values)
logchef find 'db timeout' -s 6h --no-samples   # just the match-count summary
```

`find` scans candidate columns (`service`, `service_name`, `job_name`, `app`,
`host`, `msg`) across every accessible source and ranks by match count. Restrict
with `-t <team>` / `-S <source>` if you already know roughly where to look.

## ClickHouse source — worked example

```bash
# 1. Orient
logchef sources -t platform                     # confirm app-logs is ClickHouse
logchef schema  -t platform -S app-logs         # columns + types
logchef fields  service                          # what service values exist?

# 2. Quantify — when did errors spike? (cheap: buckets, not rows)
logchef histogram 'level="error"' -t platform -S app-logs -s 6h --interval 5m

# 3. Narrow — which service dominates the spike?
logchef sql "SELECT service, count() c FROM logs.app
  WHERE level='error' GROUP BY service ORDER BY c DESC LIMIT 10" \
  -t platform -S app-logs -s 30m

# 4. Sample small
logchef query 'level="error" and service="payment-api"' \
  -t platform -S app-logs -s 30m -l 10

# 5. Pivot on a trace id pulled from a sample row
logchef query 'log_attributes.trace_id="abc123"' -t platform -S app-logs -s 1h

# 6. Widen only now, if counts stayed reasonable
logchef query 'level="error" and service="payment-api"' -s 6h -l 20
```

## VictoriaLogs source — worked example

Same loop; LogchefQL is identical, and raw aggregation uses LogsQL `| stats`.

```bash
# 1. Orient
logchef sources -t platform                     # confirm vl-app is VictoriaLogs
logchef schema  -t platform -S vl-app

# 2. Quantify
logchef histogram 'level="error"' -t platform -S vl-app -s 6h --interval 5m

# 3. Narrow — top apps by error count (LogsQL stats)
logchef sql '_time:30m level:=error | stats by (app) count() c | sort by (c) desc' \
  -t platform -S vl-app

# 4. Sample small
logchef query 'level="error" and app="checkout"' -t platform -S vl-app -s 30m -l 10

# 5. Pivot
logchef query 'trace_id="abc123"' -t platform -S vl-app -s 1h
```

## Histogram: find the spike, not the rows

`histogram` returns counts-over-time buckets — far cheaper than fetching rows,
and it tells you *where* to point steps 3–5.

```bash
logchef histogram 'level="error"' -s 6h --interval 5m
logchef histogram 'status>=500'   -s 1h --interval 1m --group-by service
logchef histogram 'level="error"' --from '2026-07-14 09:00:00' --to '2026-07-14 10:00:00'
```

`--interval` sets bucket width; `--group-by <field>` splits each bucket by a
dimension; the usual `--since` / `--from` / `--to` apply.

## Field discovery

Don't guess field names or values — they cost empty queries and confusion.

```bash
logchef schema -t platform -S app-logs   # all columns + types
logchef fields                            # list this source's fields
logchef fields service                    # observed values for `service` (autocomplete)
```

## Tail (live follow)

```bash
logchef tail 'level="error" and service="payment-api"'
logchef tail 'status>=500' --output jsonl | jq -r '.msg'
logchef tail 'level="error"' --max-lines 50        # stop after 50 rows
```

`tail` follows the server's live stream (SSE) from now; Ctrl-C to stop.
`--timeout` is the idle read timeout before it reconnects (at least 20s,
because the server sends a heartbeat every 15s).

`--poll` switches to client-side polling for servers where the stream is
unavailable. Only in that mode do `-s` (initial lookback, default `30s`; it
accepts a seconds unit), `--interval` (default `2`), and `--limit` (rows per
poll, default `100`) apply. If one poll matches more than `--limit` rows, the
oldest are dropped; raise `--limit` or lower `--interval` when stderr shows the
warning.

```bash
logchef tail 'status>=500' --poll -s 1m --interval 1 --limit 200
```

## Saved queries and collections

Reuse curated queries instead of rebuilding them:

```bash
logchef collections list                                    # personal and shared collections
logchef collections items 7                                 # links to saved queries
logchef saved-queries get 14 --output json                   # inspect without running
logchef saved-queries "Error Dashboard" --var env=prod       # fill a {{env}} variable

logchef saved-queries                                       # list saved queries
logchef saved-queries 14                                    # run by id
logchef saved-queries 'https://logs.example.com/logs/explore?team=8&source=11&id=14'
logchef saved-queries "Error Dashboard" --show-sql          # print template, variable values and origins, plus translated LogchefQL
```

Saved queries can use LogchefQL or a native language. The `TYPE` column
in the list tells you which. Variables use `{{name}}` placeholders; override with
`--var name=value`.

Saved-query variable type `day` accepts `YYYY-MM-DD` calendar dates. It renders
`'2026-11-12'` in ClickHouse SQL and `"2026-11-12"` in LogsQL and LogchefQL.
The UI labels it "Date". Type `date`, labelled "Date and time", keeps its existing
output with a time part. For `toDate(_timestamp) = {{d}}`, use `day` to avoid a
`toDate({{d}})` wrapper. The CLI sends typed variables to the server for safe
quoting per dialect.
Use `--var d=2026-11-12` without adding quotes to the value. Overrides retain
the saved variable type. Optional `[[ ]]` blocks are rendered by the server.
Date-only values reject timestamps and impossible calendar dates.

Overrides use `--var name=value` and retain the saved type. An omitted override
uses the non-empty saved value, then the saved default. Empty strings, null,
and empty arrays count as empty. Explicit `--var env=` clears the value and
bypasses the default. Repeated `--var env=prod --var env=stage` produces an
array only for saved variables with `inputType: "multiselect"`; one value
stays a scalar. Repeated overrides for other inputs fail. Unknown names and
malformed overrides fail with the saved names. Queries without variables
report that they have no variables.
Saved-query `--show-sql` prints the template and each resolved variable's
name, type, value, and origin (`--var`, saved value, default, or unset).
Unset variables print without a null value. LogchefQL also prints the
server's translated query, SQL for ClickHouse or LogsQL for VictoriaLogs,
without executing the query.

## Handing off to the UI

When the question is visual (time-series shape, drill-down, sharing), stop and
open the explorer:

```bash
logchef open 'level="error" and service="payment-api"'   # open current source+query in browser
logchef open --print                                     # just print the URL (for pasting)
```
