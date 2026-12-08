# RFC 0008: Scheduled reports

Status: Implemented (v2.8.0), except destinations as recipients.
Date: 2026-11-15
Authors: Karan Sharma

This is the record of a shipped design. The code is the source of truth. The
full proposal is in Git history:
`git show 01fe112d:rfcs/0008-scheduled-reports.md`. Code comments that cite a
section or a unit of this RFC (R8, R9) refer to that text.

## Decisions

1. The email is HTML built on the server. A stat panel becomes a tile, a
   table panel a table and a chart a table with bars. The server renders no
   chart image and runs no browser.
2. A report runs with the access of its owner, checked again at every run.
   It never uses the admin bypass.
3. A Logchef user who receives a report sees only the panels the UI would
   show that user. An external address needs a setting that only a global
   admin turns on, and it receives what the owner can reach.
4. A schedule is a typed object (hourly, daily, weekly or monthly) with one
   IANA timezone. The same timezone sets the report's time range.
5. One report has one run in flight, and a recipient gets an edition at most
   once. Every run and delivery lands in a history.

## Why

- **No headless browser.** It adds a Chromium binary to a product that ships
  as one Go binary, holds a browser session with the owner's access, and a
  screenshot cannot lock panels per recipient.
- **No chart images drawn in Go, no PDF.** A second chart implementation
  drifts from the frontend's, and many mail clients hide images.
- **Not a link with no data.** A reader on a phone wants the number.
- **The owner's identity, never a system identity.** A report would become a
  way around team access. A report owned by a global admin reaches only the
  teams that admin is a member of, because an unattended job with
  instance-wide reach is a larger risk than a locked panel.
- **Access is checked at every run and never stored.** A stored grant keeps
  working after the owner leaves the team.
- **Panels lock per recipient**, as the dashboard does per viewer. Sending
  the owner's view to every user would be a second, weaker access model.
  Skipping a recipient who cannot reach every source would make a mixed-team
  report useless for most readers.
- **A recipient's class comes from the users table at send time**, not from
  the row kind. An address that was external when added and belongs to a user
  today is a Logchef user.
- **No raw cron.** Cron allows a report every minute, which is an alert with
  worse semantics. The lower bound is one hour.
- **An interrupted run is not resumed.** A missed edition costs less than a
  duplicate.
- **The report's timezone replaces the viewer's.** A report has no viewer,
  so every recipient gets the same numbers. The window comes from the tick's
  due time, not the start time, so a late run covers the same window.
- **Reports use the job runner of RFC 0006 and not the delivery queue.**
  Report delivery owns its retries and records.
- **Deleting a dashboard or a saved query deletes its reports.** The delete
  dialog states the count.

## Left out on purpose

- A report on an Explorer saved view. It needs a server-side way to run a
  view (RFC 0007).
- Reports from raw query text. A report points at a stored dashboard or
  saved query, so the query has one place to edit.
- An exact calendar month as a time range.
- A per-member opt-out for team recipients.
- Comparison deltas on stat tiles.
- Reports in provisioning TOML.
- Reusing export jobs for the attachment. They run only on ClickHouse and
  write to local disk.

## Not built

- Destinations of RFC 0006 (Slack, webhook, PagerDuty, email destinations)
  as recipients (unit R12). Those finish in the delivery queue after the run
  ends, so they need a pending delivery state and its reconciliation, which
  has no design. When email destinations are added, each must expand into
  users and addresses and go through the per-recipient rules. No destination
  receives the owner's view as a whole.
- Dashboard variables in a report. The dashboard blob has none (RFC 0003).

## Source of truth

- User documentation: `docs/src/content/docs/features/scheduled-reports.md`.
- Models and schedule validation: `pkg/models/reports.go`.
- Run identity: `ReportPrincipal` in `internal/core/access/access.go`.
- Save rules, run flow and recipients: `internal/core/reports.go`,
  `internal/core/report_runs.go`, `internal/core/report_recipients.go`,
  `internal/core/report_dashboards.go`.
- Rendering, windows and mail: `internal/reports/`. Its number formats share
  `pkg/models/testdata/report_number_cases.json` with the frontend.
- One run per tick and per report: `internal/store/storetest/reports.go` and
  `internal/core/report_runs_race_test.go`.
- Only the owner and global admins read a run's error text:
  `internal/server/security_hygiene_test.go`.
