# RFC 0006: Alerting v2

Status: Partly implemented (v2.8.0). Phase 2 is not built.
Date: 2026-11-15
Authors: Karan Sharma

This is the record of a shipped design. The code is the source of truth. The
full proposal is in Git history: `git show 01fe112d:rfcs/0006-alerting-v2.md`.
Code comments that cite a section or a unit of this RFC (A1, J2, D2, S1, Q1)
refer to that text.

## Decisions

- A rule keeps one state row per group and notifies per group. One pure
  function, `Transition`, holds every state rule, and the scheduler and the
  backtest both call it.
- A rule states what an empty result means: `zero`, `no_data` or `keep`.
- A silence mutes notifications and never stops evaluation. A weekly schedule
  on a silence is the maintenance window.
- A backtest replays the rule at past instants, at most 120 evaluations, and
  reports its coverage.
- Notification targets are reusable destinations (email, webhook, Slack,
  PagerDuty). A delivery row commits in the transaction that changes the
  state, and a queue sends and retries it.
- `internal/jobs` is the only scheduler. A job is a row, a replica claims it
  with a lease, and a handler calls `Hold` inside its write transaction.
  Reports and the schema advisor use the same runner.
- Three packages, three concerns: `internal/jobs` owns schedules and claims,
  `internal/notify` owns destinations and delivery, `internal/alerts` owns
  the state machine, silences and backtest.

## Why

- **A claim per job, not leader election or advisory locks.** One SQL
  statement works on SQLite and Postgres and spreads the work. An advisory
  lock ends with a pooled connection, and SQLite has none.
- **`Hold` inside the write transaction.** Fencing only the job completion
  let a stalled run commit older state after a newer run.
- **Instances are stored, not derived from open history rows.** The `no_data`
  and `keep` policies must remember `ok` groups, which have no history row.
- **Destinations replace inline targets.** Keeping both would leave two ways
  to say where a notification goes, forever.
- **A queue, not an inline send.** A slow receiver would delay every later
  rule, and a crash between the state change and the send would lose the
  notification. Each delivery row has its own reservation, because the runner
  allows two handlers after a stall.
- **One delivery row per email recipient.** A retry after a partial SMTP
  failure must not mail the recipients that already succeeded. An error after
  `DATA` is `unknown` and is not retried.
- **Two webhook payload versions.** A grouped rule cannot fit a single
  `value`, and a strict receiver breaks on a new `status`. Migrated
  destinations stay on version 1, byte for byte.
- **A silenced rule still evaluates.** Otherwise the state at the end of the
  silence is unknown and history has a hole exactly where a deploy happened.
- **Backtest by replay, not one bucketed query.** Buckets cannot rebuild a
  lookback that cuts a bucket, and an exact average needs partial aggregates
  that RFC 0005 does not compile. The cap of 120 with a stated coverage is
  honest about what it checked.
- **No rolling upgrade.** The old binary evaluates without instances, so two
  versions would disagree on state.
- **Anyone who can see the source and holds `alerts:write` may silence.** An
  on-call engineer must be able to mute a rule they did not write.
- **A request with `webhook_urls` or `recipient_user_ids` gets 400**, even
  with an empty array. A script that clears targets must not appear to
  succeed while doing nothing.

## Differs from the proposal

- Every destination type gets one message per group, not one per rule and
  tick. A silence then holds or cancels exactly the delivery of the group it
  mutes, and history finds each delivery by its episode. The cost is volume
  when many groups change in one tick.
- A message over 256 KiB is stored as `failed` and not sent.
- Alert email is plain text.

## Left out on purpose

- A pending period ("for 5 minutes") and flap damping.
- Escalation, on-call schedules and acknowledgement. PagerDuty owns them.
- Regex matchers in silences.
- A Slack app with a bot token. Incoming webhooks only.
- Custom headers or request signing on webhooks.
- An LLM-written summary at fire time.
- Rules and destinations in provisioning TOML.
- Encryption of destination secrets at rest. Source passwords follow the same
  rule, and encrypting both belongs in one change.
- Multi-query and composite conditions.

## Not built

Phase 2 waits for the log patterns RFC (`rfcs/0002-log-patterns-and-compare.md`):

- New-pattern rules (units P0 and P1).
- Triage on fire (P2). Webhook version 2 sends `triage` as null.
- Ask Chef context from triage (P3).

## Source of truth

- User documentation, with the upgrade steps:
  `docs/src/content/docs/features/alerting.mdx`.
- State machine: `internal/alerts/transition.go`, `internal/alerts/evaluate.go`.
  Silences: `internal/alerts/silence.go`. Backtest: `internal/alerts/backtest.go`.
- Job runner: `internal/jobs/runner.go`, `internal/jobs/schedule.go`, with the
  claim and takeover tests in `internal/jobs/jobs_test.go` and
  `internal/store/storetest/jobs.go`.
- Destinations, queue and senders: `internal/notify/`, with
  `internal/store/storetest/deliveries.go`. Payload goldens:
  `internal/alerts/webhook_golden_test.go` and
  `internal/alerts/webhook_v2_golden_test.go`.
- Access rules: `internal/core/destinations.go`, `internal/core/silences.go`.
- Upgrade of existing rules and targets: `internal/store/sqlite/upgrade_test.go`
  and the `alert_*_upgrade.go` files in `internal/store/storetest/`.
