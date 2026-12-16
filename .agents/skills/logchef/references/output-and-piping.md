# Output and piping reference

## Formats

Set with `--output <fmt>` on `query`, `sql`, `tail`, `collections`,
`saved-queries`, `find`, `schema`, `sources` (support varies per command).

| Format | Shape | Best for |
|---|---|---|
| `text` (default) | one formatted, syntax-highlighted line per row | humans at a TTY |
| `jsonl` | one JSON object per line (raw columns) | **agents / piping to `jq`** |
| `json` | single pretty-printed object: `logs`, `count`, `stats`, `columns`, generated query | one-shot structured capture |
| `json-flat` | like `jsonl`, but a JSON `msg` field is merged up into top-level keys | logs whose `msg` is itself JSON |
| `table` | aligned columns (first ~6 non-internal + `_timestamp`) | quick eyeball |
| `msg` | just the `msg` field (or first column) per row | grepping message text |
| `csv` | server-side CSV export, streamed | **`sql` only**; spreadsheets, large pulls |

`tail` supports `text`, `jsonl`, `msg` only. `find` supports `text`, `json`,
`jsonl`. Listing collections/saved-queries rejects `msg`/`json-flat`.

## Clean output for machines

- **Pass `--output-version 2`** (requires a CLI newer than 0.5.0) in agent
  invocations for deterministic exit codes and uniform JSON envelopes. Prefer
  the flag over `LOGCHEF_OUTPUT_VERSION=2` because it fails loudly on older
  CLIs instead of silently falling back to v1 (or check `logchef --version`
  first before setting the env var; an empty `LOGCHEF_OUTPUT_VERSION=` is
  treated as unset / `1`). Version 1 (`--output-version 1`, the default) stays
  backward-compatible for existing scripts.
- **Stream discipline:** stdout carries only data (and the v2 JSON error object
  when any machine-readable `--output` format fails under v2). Spinners, stats,
  hints, deprecation notices, and update checks go to stderr and are silenced
  by `--quiet` / `-q`.
- Prefer `--output jsonl` for log rows — newline-delimited, no pretty-printing,
  streams.
- Row stats (`N logs | Xms | Y rows read`) print to **stderr** and only when
  stdout is a TTY, so a pipe gets pure data on stdout.
- Add `--no-highlight` to guarantee no ANSI color codes leak into text output
  (highlighting is auto-disabled when stdout isn't a TTY, but be explicit in
  scripts).
- `--no-timestamp` hides the timestamp column in `text` output.

## Output version 2 (agent contract)

Opt in with `--output-version 2` (or `LOGCHEF_OUTPUT_VERSION=2` after checking
`logchef --version`):

### Exit codes

| Code | Meaning | When it happens |
|---|---|---|
| `0` | Success | Command succeeded |
| `1` | Unexpected error | Local I/O error, unreadable response, unclassified failure |
| `2` | Usage error | Unknown flag, missing required argument, bad flag combination (`clap`) |
| `3` | Auth error | `401`, missing/expired/revoked token, `session_required` |
| `4` | Forbidden / policy | `403`, missing scope, expired OAuth write grant, `approval_required`, `outbound_approval_required`, managed resource |
| `5` | Not found | `404`, or a name lookup matched zero objects |
| `6` | Conflict / ambiguous | `409` / `412` / `428`, revision mismatch, idempotency conflict, or a name lookup matched more than one object |
| `7` | Invalid input | `400` / `422` / `413` / `415`, bad local JSON/schema/syntax, invalid `--id` value |
| `8` | Transient / retryable | `408`, `429`, `5xx`, `too_many_pending_approvals`, network timeout, connection, or stream error — retry reads; for writes, re-list or check before retrying |

Under default v1, every error exits `1` (plus `2` for clap usage errors).

### Error JSON (`--output-version 2 --output json|jsonl|json-flat|csv|msg`)

On failure, stdout receives one JSON object (preceded by a newline if partial
streamed output did not end in one) and stderr receives a short human summary:

```json
{
  "error": {
    "status": 403,
    "error_type": "outbound_approval_required",
    "message": "Attaching an outside notification destination is not allowed for OAuth sign-ins.",
    "hint": "this alert sends to an outside destination and requires a browser session in the web UI or an API token",
    "retryable": false
  }
}
```

Ambiguous name lookups (exit `6`) include `"candidates": [{"id": 12, "name": "404"}, ...]`.

### Paged list envelope (`--output-version 2 --output json`)

Commands with cursor pagination (such as `logchef audit list --output json`)
return:

```json
{
  "items": [ ... ],
  "next_cursor": "opaque-cursor-or-null"
}
```

Pass `--cursor <next_cursor>` to fetch the next page, or `--all` to walk every
page (which sets `"next_cursor": null`). Under v1, `audit list --output json`
remains a bare JSON array.

### Uniform write envelope (`--output-version 2 --output json`)

Write commands (`alerts create|update|pause|resume|delete|resolve`,
`silences create|update|delete`) return:

```json
{
  "action": "updated",
  "dry_run": false,
  "data": { ... },
  "changes": { "threshold_value": { "from": 10, "to": 25 } },
  "preview": { ... }
}
```

`action` is one of `created`, `updated` (including `alerts resolve`),
`unchanged` (e.g. `alerts create --if-not-exists`, a no-op `pause`/`resume`, or
an update/dry-run with an empty diff), or `deleted`. `data` is always the
resource object (alert or silence) for both real writes and dry runs, with
preview-only metadata such as `group_by_changed` inside `data`. `changes`
appears on updates and update dry runs when fields changed, and is omitted
otherwise. `preview` holds the live test evaluation result from
`alerts create|update --dry-run` when run, and is omitted otherwise. Under v1,
`alerts` and `silences` keep their `{"action","id","saved","alert"|"silence"}`
shape.

### Identifier disambiguation (`--id` / `--name`)

Commands that accept a positional ID or name (`alerts get|update|delete|pause|resume|resolve|history|instances`,
`saved-queries`, `collections`, `advisor`) treat all-digit strings as numeric IDs
under v2 (legacy `collections` keeps name-first lookup under v1 unless `--id`,
`--name`, or `--output-version 2` is passed). Pass the boolean flag `--name`
(for example `logchef alerts get 404 --name`) to force name lookup for a numeric
name such as `"404"`, or `--id` (for example `logchef alerts get 42 --id`) to
force numeric ID parsing (invalid non-numeric IDs with `--id` exit `7` under v2).

```bash
logchef --output-version 2 query 'status>=500' -s 15m --quiet --output jsonl | jq -r '.msg'
logchef --output-version 2 query 'level="error"' -s 1h --output jsonl | jq -r 'select(.service=="api") | .msg'
logchef --output-version 2 query 'level="error"' -s 1h --output json  | jq '.count, .stats.rows_read'
logchef --output-version 2 query 'level="error"' -s 5m --output msg | grep -i timeout
```

## jq recipes

```bash
# Unique services seen in the window
logchef query 'level="error"' -s 1h --output jsonl | jq -r '.service' | sort | uniq -c | sort -rn

# Pull one field out of a JSON msg (use json-flat so nested keys hoist up)
logchef query 'level="error"' -s 1h --output json-flat | jq -r '.trace_id'

# Count rows client-side
logchef query 'status>=500' -s 15m --output jsonl | wc -l
```

## Highlighting (text output only)

```bash
logchef query 'level="error"' --highlight 'red:timeout,refused' --highlight 'yellow:retry'
logchef query 'level="error"' --disable-highlight <group>       # turn off a configured group
logchef query 'level="error"' --no-highlight                    # all off
```

`--highlight COLOR:word1,word2` adds ad-hoc rules on top of configured ones.

## Stdin (`sql`)

Read a query from stdin with `-`:

```bash
cat query.sql | logchef sql -
echo "SELECT count() FROM logs.app WHERE level='error'" | logchef sql - -s 1h
```

## Streaming large result sets

`sql --stream --output jsonl` streams rows directly from the server (only
`jsonl` is valid with `--stream`); `sql --output csv` runs an export job and
streams the finished file. Both bump the timeout floor to 120s. See
`clickhouse-sql.md`.
