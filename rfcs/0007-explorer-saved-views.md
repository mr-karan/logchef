# RFC 0007: Explorer saved views

Status: Implemented (v2.8.0)
Date: 2026-11-15
Authors: Karan Sharma

This is the record of a shipped design. The code is the source of truth. The
full proposal is in Git history:
`git show 01fe112d:rfcs/0007-explorer-saved-views.md`. Code comments that cite
a section of this RFC refer to that text.

## Decisions

- A saved view is its own stored object, not an extension of saved queries.
  It belongs to one source and holds columns with order and widths, sort,
  display mode, histogram grouping, an optional LogchefQL filter and an
  optional time range. The grouping was added after v2.10.0, as an optional
  part of version 1 and without a migration.
- Three scopes: personal, team and source. Each scope can mark one default
  per source. Personal wins over team, team over source.
- The Explorer URL names the active view as `view=<id>`, next to any target.
- A share link carries a copy of the layout and no view id.
- The view's filter and time range fill what a location leaves open. They
  never overwrite a query the user typed. "Reset to view" is the one action
  that does.
- A view has no column-filter structure. Header filters are query state.

## Why

- **Not a saved query.** Opening a saved query replaces the editor text, and
  a view must stay while the user runs other queries. A saved query also
  cannot be private or empty.
- **Not user preferences.** A preference cannot be shared with a team.
- **Not in collections.** That needs a third link table and a second place to
  look. A view is picked from its source, in the Explorer.
- **A default is a flag on the row** with a partial unique index, not a
  mapping table.
- **A share copies the layout.** A recipient cannot read a personal view, and
  a deleted view would break old links.
- **Column names are not validated on save.** That would call the log
  database on every save, VictoriaLogs has no fixed column list, and a view
  must keep working after a column is dropped.
- **Unsaved changes to a view persist in the browser.** A member who cannot
  edit a team view would otherwise lose a resized column on every reload.
- **A default applies only when the browser has no remembered choice.** A new
  team default does not move users who already picked a view.
- **A view grants no access and its filter is not a row restriction.** Every
  view route sits behind the team's link to the source.
- **The caps bound growth and are not quotas.** Concurrent creates can exceed
  a cap by the number of concurrent requests.

## Left out on purpose

- Native SQL as a view's filter. A SQL query names its own columns, so it is
  a saved query.
- Wrap, row limit and the fields panel in a view. The
  definition is versioned, so a part can be added without a migration.
- Views for dashboards and alerts.
- `logchef query --view`.
- Team views in provisioning TOML. Only source views, so the reconciler needs
  no rule for a view that a team edits.
- A server-side way to run a view, which a report on a view would need.

## Source of truth

- User documentation: `docs/src/content/docs/features/saved-views.mdx`.
- Definition, limits and validation: `pkg/models/saved_view.go`.
- Scope and permission rules: `internal/core/saved_views.go`, with
  `internal/server/saved_view_handlers_test.go` and
  `internal/store/storetest/saved_views.go`.
- Layout in share links: `pkg/models/query.go`.
- Provisioned source views: `internal/config/provisioning.go`.
- Explorer: `frontend/src/lib/savedViewLayout.ts`,
  `frontend/src/api/savedViews.ts`.
- CLI: `cli/crates/logchef-cli/src/commands/views.rs`.
