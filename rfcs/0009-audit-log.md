# RFC 0009: Structured audit log

Status: Implemented (v2.8.0)
Date: 2026-11-15
Authors: Karan Sharma

This is the record of a shipped design. The code is the source of truth. The
full proposal is in Git history: `git show 01fe112d:rfcs/0009-audit-log.md`.
Code comments that cite a section or a unit of this RFC refer to that text.

## Decisions

- One envelope, `models.AuditEvent`, describes every event. Actions are named
  `<resource>.<verb>`, and the verb never encodes the outcome.
- Events go to the `audit_events` table and, as one JSON line each, through
  `pkg/logger`.
- A mutating route declares its action as its Fiber route name, and one
  middleware records the event. A route with neither an action nor a written
  exemption fails a test.
- Configuration and access changes fail closed: the event is inserted in the
  transaction of the change, and a failed insert rolls the change back with
  a 503. So do API token creation and exports: no credential and no log data
  leaves the server without a stored event. Startup provisioning and admin
  bootstrap fail closed and stop startup. Sign-in, sign-out, test sends,
  reads, query runs, OAuth protocol revocations and scheduler pauses fail
  open.
- Only a global admin reads events, by session or with an API token that has
  `audit:read`. Nobody updates or deletes an event through the API.

## Why

- **Both a table and a log line.** The table alone has no fallback when an
  insert fails and keeps audit data inside the application. The log line
  alone has no viewer. Shipped off the host, the log line is also the copy
  that a person with database access cannot edit, which is why the table has
  no hash chain.
- **The call sits in `internal/server`, not `internal/core`.** Core functions
  have no principal and no request metadata. `internal/core` hands back the
  before and after models and the handler turns them into fields.
- **Before and after come from the transaction that writes.** A read before
  the call sits outside the lock, so the diff could blame this actor for
  another admin's change.
- **An allowlist of fields, not a diff from JSON tags.** A default-allow diff
  leaks the first field that someone forgets to tag.
- **Synchronous inserts, not the async queue of query history.** A queue
  drops events under load and cannot fail closed.
- **The event shares the change's transaction (since M2).** An event
  recorded after the commit could be lost while the change stood: under load,
  24 concurrent dismissals once left 15 events. A core function that owns
  its transaction takes a `record` hook that runs last inside it; a handler
  whose write is plain store calls runs it in `auditedTx`. A handler-wide
  transaction was rejected: it would hold SQLite's writer across network
  work and response rendering.
- **No database triggers.** A trigger does not know the actor and would
  record secrets unless each one named its columns.
- **Sign-in fails open.** A broken audit table must not lock every admin out
  of the instance they need to repair.
- **Retention lives in the config file, not in settings.** An admin with a
  session cannot shorten it from the UI and then wait.
- **Refused requests are not events**, except a failed sign-in. Group
  middleware rejects a request before the final route matches, so the record
  would be inconsistent.
- **`audit:read` is not in the read-only token preset**, and no MCP or OAuth
  caller can read events. They hold emails and IP addresses.

## Differs from the proposal

- The proposal recorded no query execution and kept all query text out of
  events. Since v2.8.0 every query run is a `query.run` event with its text
  as sent. Stored query text (saved queries, alerts) is still recorded as a
  digest.

## Left out on purpose

- A viewer for team admins or for a user's own events. `team_id` is on the
  envelope, so a later route can filter by it.
- Scheduler run records. Alert history and report run history own them.
- A general event bus. Nothing subscribes to events.
- A Logchef source over Logchef's own logs as the only store.

## Source of truth

- Operator documentation, which lists every action and what never enters an
  event: `docs/src/content/docs/operations/audit-log.md`, held complete by
  `TestEveryActionIsDocumented`.
- Envelope: `pkg/models/audit.go`. Actions: `internal/audit/actions.go`.
  Field allowlists: `internal/audit/views.go`, `internal/audit/fields.go`.
  Recorder: `internal/audit/recorder.go`.
- Middleware and staging: `internal/server/audit.go`. The transactional
  adapter and the list of fail-closed routes: `internal/server/audit_write.go`.
- Every fail-closed route rolls back on a failed insert, on SQLite and
  Postgres: `internal/server/audit_tx_test.go` and its case tables, held
  complete by `TestEveryAuditedRouteHasAnAuditPolicy`.
- Every mutating route has a decision:
  `TestEveryMutatingRouteHasAnAuditDecision` in
  `internal/server/audit_routes_test.go`.
- Secrets and stored query text stay out: `internal/audit/audit_test.go` and
  `internal/server/audit_content_test.go`.
- Fail-closed exports and tokens: `internal/server/audit_exports_test.go`.
- Pruning: `internal/server/audit_prune_test.go`.
