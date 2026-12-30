# RFC 0012: Agent parity for the CLI and MCP

Status: Accepted
Date: 2026-12-11
Authors: Karan Sharma

## Summary

Logchef should be 100% driveable by agents through the CLI or MCP. Every
action in the web UI must have a CLI command, and an MCP tool where that makes
sense for agents. Exceptions sit on an explicit human-only or exempt list, and
a CI check holds parity at 100%.

Baseline verified against `develop` at `4b4fd542`; **P1** subsequently landed on
`develop` at `e61994e8` (adding `POST /api/v1/alerts/preview`,
`PUT /api/v1/alerts/:alertID/preview`, CLI `alerts get|history|instances|create|update|delete|pause|resume|resolve`,
and CLI `silences create|update|delete`):

- `internal/server/server.go` and `internal/server/mcp_handlers.go` register
  **176** baseline Fiber routes (`76 GET`, `53 POST`, `20 PUT`, `27 DELETE`),
  including `GET /*`, plus **2** alert preview routes from `P1` (`e61994e8`),
  for **178** total routes. Seventeen are protocol or infrastructure routes
  (`n/a`).
- Of the remaining 159 baseline routes (at `4b4fd542`, before `P1` closed the
  alert/silence write and alert inspection routes), the CLI covered **31**
  fully (`yes`), **7** partly (`partial`), **6** in `P1` (`alerts` and
  `silences` writes, now landed in `e61994e8` along with `alerts get|history|instances|resolve`
  and the 2 preview routes), and **115** not at all (`no`).
- MCP covers **23** fully (`yes`), **6** partly (`partial`), **0** in flight,
  and **130** not at all (`no`). All 29 MCP tools read; `test_alert` and
  `backtest_alert` evaluate unsaved rules without writing.
- **9** routes are browser-session-only today (8 behind `requireSession` plus
  `POST /api/v1/auth/logout`). **48** REST routes are reachable by OAuth
  sign-in (`internal/oauth/scopes.go` allows 10 read scopes only). **102**
  baseline REST routes (plus `P1`'s 2 alert preview routes) require an API
  token or browser session. **17** are public or protocol/transport routes
  (`POST /mcp` takes an OAuth MCP-audience token).
- **16** web UI actions are purely client-side and need no route, CLI command,
  or MCP tool of their own. Appendix A lists every route and client-only
  action.

All operator decisions are settled (see [Decisions](#decisions)):

1. **MCP gains write tools behind OAuth step-up consent**, shared with the
   CLI, including dynamically registered MCP clients (behind
   `oauth.allow_dcr_writes`, default `false`), short (~24h) expiring write
   grants, default-off per-area write checkboxes, profile revocation,
   `"via <client> sign-in"` audit attribution, and a fail-closed admin setting
   (`oauth.writes_enabled`) that turns OAuth writes off entirely.
   API-token-only MCP writes is documented as the rejected alternative.
2. **Human-only actions become server policy** (`requireSession` + Origin
   check) across 14 existing token-accepting mutations plus `test-email`,
   closing the hole where a `*` API token can mint another `*` API token.
3. **Dry runs use dedicated preview routes** (`<write route>/preview` or
   `POST <collection>/preview`) for the six families where validation or
   cascades matter (alerts, saved queries, saved views, dashboards, reports,
   sources) — never `?dry_run=true`, so old or mixed-version servers fail
   safely with 404/405.
4. **A CI parity gate** walks the live Fiber registry, validates the checked-in
   manifest (with closed-enum exemption reasons) against a frozen planned-route
   set (`planned.txt`), checks MCP tool registration and scope maps, and
   validates clap commands and Tier A bundled skills in Rust unit tests.
5. **P1 has landed on `develop` (`e61994e8`)** (CLI alert inspection/writes,
   silence writes, and alert preview routes `POST /api/v1/alerts/preview` and
   `PUT /api/v1/alerts/:alertID/preview`). **P3** (OAuth step-up writes for CLI
   and MCP) is the next in-flight slice, landing after `P2` and `P4`
   (`P1 → P2 → P4 → P3 → P5 …`).

Six security preconditions (`S1`–`S6`) gate the rollout, and **18** coherent
commits (`P1`–`P18`, with `P1` landed) close the backlog to zero.

## Problem

An agent investigating an incident in Logchef can search logs, inspect schemas,
plot histograms, read dashboards, and backtest a candidate alert rule, then
stops cold: it cannot save the query, pin it to a collection, add a panel to a
dashboard, or create the alert rule. It hands the operator a checklist to click
through in the browser.

| Surface | State on `develop` (`e61994e8`, after `P1`) |
|---|---|
| CLI (`cli/crates/logchef-cli/src/cli.rs`, 29 top-level commands) | Reads, queries, `reports run` (plain text, no `--output json`), and `P1`'s alert/silence writes (API token only). All other writes remain missing. |
| MCP (`internal/mcp/`, 29 tools, 3 resource templates, 2 prompts) | Strictly read-only (`toolScopes` holds only read scopes; `POST /mcp` rejects API tokens and sessions). |
| OAuth (`internal/oauth/scopes.go`, `clients.go`) | 10 read scopes in `ReadScopes`; no write, report, query-share, audit, or admin scopes. Static clients only (`logchef-cli`, `logchef-mcp`, `auth.oauth.clients`). `requireAdmin` refuses all OAuth callers. |
| API tokens (`pkg/models/auth.go`) | Arbitrary scopes up to `*`; no short write expiry; the only non-browser credential that can mutate state today. |

Five concrete gaps block safe agent parity:

1. **No safe-by-default write credential.** Writing today requires a long-lived
   API token in a config file or environment variable. An agent reading
   untrusted log rows with that token has full authority over every scope the
   token carries, indefinitely.
2. **Server authorization assumes no delegated writes.** Seven places in
   `internal/core/` check `user.Role == models.UserRoleAdmin` directly instead
   of `access.Principal.RequireGlobalAdmin()`, write scopes cover entire route
   families (`alerts:write` includes silences, deletes, and resolve-all), and a
   `*` PAT can call `POST /api/v1/me/tokens` to mint another `*` PAT that
   outlives revoking the first.
3. **No machine-stable CLI contract.** `ui::report_error` (`cli/crates/logchef-cli/src/ui.rs:329`)
   emits JSON on stdout only for `Error::AuthRequired`; every other failure
   exits `1` with plain text. `audit list --output json` prints a bare JSON
   array (`commands/audit.rs:110`), while `reports run` has no `--output json`
   flag at all (`commands/reports.rs:148`).
4. **No mechanical parity invariant.** New UI features add routes in
   `internal/server/server.go` without CLI commands or MCP tools. RFC 0009
   solved the identical drift problem for auditing with
   `TestEveryMutatingRouteHasAnAuditDecision` (`internal/server/audit_routes_test.go:100`).
5. **CLI naming debt.** `logchef collections` calls `Client::list_collections`,
   which hits `GET /api/v1/saved-queries` (`cli/crates/logchef-core/src/api/mod.rs:537`).
   Zero CLI commands reach the 16 `/api/v1/collections` routes. `Client::get_saved_query`
   (`mod.rs:560`) exists in `logchef-core` with no CLI caller.

## Goals and non-goals

Goals:

- Every web UI action has a CLI command unless explicitly classified human-only
  or exempt.
- Every investigation and work-product action that makes sense for an agent has
  an MCP tool.
- Interactive agents acquire write access via explicit, short-lived, revocable
  OAuth step-up consent; unattended CI/cron agents use scoped service-account
  API tokens via the CLI.
- Destructive, outbound, and access-delegating writes by grant holders require
  per-action human approval bound to the action, object, revision, and payload.
- Writes where validation or cascades matter (alerts, saved queries, saved
  views, dashboards, reports, sources) support safe dry-run preview; creates
  and sends support idempotent retry across HTTP and MCP; all commands support
  machine-readable JSON/errors/exit codes and transactional audit attribution.
- CI fails when any route lacks a parity decision or any planned backlog item
  grows silently.

Non-goals:

- A separate agent API. Both the CLI and MCP drive the same HTTP handlers and
  `internal/core` functions the web UI uses.
- Parity for browser-only state and convenience shortcuts (Appendix A,
  "Client-side only").
- Exposing Ask Chef (`POST /api/v1/ask-chef/turns`) or AI SQL generation
  (`POST .../generate-sql`) to external agents; agents bring their own model
  and call MCP or the CLI directly. Ask Chef stays read-only via
  `access.AssistantPrincipal`.
- A declarative Terraform provider or whole-instance `apply` CLI; TOML
  provisioning (`internal/provisioning/`) already owns declarative teams and
  sources.

## Design

### What "100% driveable" means

Every Fiber route receives one of four tiers in `internal/parity/manifest.json`:

| Tier | Meaning | CLI | MCP | Write credential |
|---|---|---|---|---|
| **A. Agent** | Investigation, work products, and safe lifecycle operations | Yes | Yes (unless `mcp_exempt`) | OAuth step-up grant (per action + S4 where required) or API token |
| **B. Operator** | Instance, team, source, silence, destination, report create/delete, and bulk admin work | Yes | No | API token or session (non-admin Tier B reads stay OAuth-readable) |
| **C. Human-only** | Credentials, identities, roles, passwords, settings, consent, approvals, sign-in | No | No | Browser session only + Origin check (enforced by server, S5) |
| **D. Exempt** | Protocol, infrastructure, UI-only state, transport variants, AI assistant | No | No | n/a |

Tier A areas are: Explore queries and metadata, saved queries, saved views,
collection curation, alert rules, dashboards, query shares, and inside-only
scheduled reports. Silences and notification destinations start in Tier B.

MCP stops making sense — and stays exempt even for Tier A/B routes — in five
cases:

1. **Streams and bulk files.** Live tail SSE (`GET .../logs/tail`), streamed
   exports (`POST .../logs/export`), async CSV export jobs (`.../exports/*`),
   and NDJSON audit exports (`GET /admin/audit-events/export`). `/mcp` is
   stateless JSON with streaming disabled (`server.WithDisableStreaming(true)`
   in `internal/mcp/server.go:87`), and a model context window is the wrong
   sink for multi-megabyte exports. The CLI owns these.
2. **Bulk administration.** Users, service accounts, teams, memberships,
   source links, sources, schema advisor management, and settings. These run
   from runbooks or CI, not chat, and sit behind `requireAdmin`, which refuses
   OAuth tokens.
3. **Secret-bearing inputs.** Source DB passwords, webhook URLs containing
   tokens, PagerDuty routing keys, Alertmanager credentials, and SMTP
   passwords. MCP tool arguments pass through the model provider and land in
   host transcripts. Tier B CLI commands read secrets from files or stdin
   (never argv).
4. **Interactive human approval.** Sign-in, password changes, OAuth consent,
   Connected Apps revocation, and S4 action approvals are the human control
   plane; exposing them to the agent removes the control.
5. **Instance-wide PII reads.** `GET /admin/audit-events` and
   `GET /admin/query-stats` contain emails and IP addresses; RFC 0009 already
   excludes them from OAuth and MCP.

### Settled: MCP and CLI writes via OAuth step-up consent

**Decision (settled):** MCP gains write tools for Tier A behind the same OAuth
step-up consent flow used by the CLI (`logchef auth --allow-writes <areas>`).
This applies uniformly to built-in clients (`logchef-cli`, `logchef-mcp`),
configured hosted web clients (`auth.oauth.clients`), and dynamically
registered MCP clients (when RFC 7591 DCR or Client ID Metadata Documents is
enabled).

#### How step-up consent works

1. **Append-only scope encoding (`internal/oauth/scopes.go`, `storage.go`).**
   `ReadScopes` stays append-only at bits `0..15` (`reports:read` appends at
   bit 10). Write scopes occupy an append-only `WriteScopes` slice at bits
   `16..31` (widening `parseAccessTokenID` in `internal/oauth/storage.go:254`
   from `uint32` to `uint64`, which stays wire-compatible with existing decimal
   masks). On the OAuth wire, write areas use standard Logchef scope names
   (`alerts:write`, `saved_queries:write`, `saved_views:write`,
   `collections:write`, `dashboards:write`, `query_shares:write`,
   `reports:write`), so standard MCP hosts and RFC 6750 `WWW-Authenticate`
   challenges interoperate without custom protocol extensions. On the server,
   every `AuthOAuth` caller is still narrowed by the S2 per-action allowlist —
   holding `alerts:write` in an OAuth grant never grants silence writes or
   unapproved deletes.
2. **Explicit write section on the consent screen (`internal/oauth/consent.go`,
   `frontend/src/views/oauth/OAuthConsent.vue`).**
   - Displays a clear client identity header: client display name, trust badge
     (`Built-in CLI`, `Built-in local MCP`, `Admin-configured app`, or
     `Dynamically registered — unverified`), `client_id`, target resource
     (`/api` or `/mcp`), and the exact **redirect URI host/origin** (e.g.
     `http://127.0.0.1:54321/callback` or `https://app.example.com/oauth/cb`).
   - Splits requested permissions into **Read access** and a visually distinct
     **Write access (temporary — expires in 24 hours)** section.
   - **Writes off by default:** every write-area checkbox initializes
     **unchecked**. Clicking Approve with no write boxes ticked succeeds as a
     read-only grant (`POST /api/v1/oauth/requests/:requestID/decision` accepts
     `approved_write_scopes []models.TokenScope`, intersected with the
     request's requested write scopes). The user can grant read-only or a
     subset of requested write areas.
3. **Short write expiry checked per request.**
   `oauth_grants` gains `write_scopes` (or stores read and write scopes with a
   separate `write_expires_at TIMESTAMP NULL`). When any write scope is
   approved, `write_expires_at = now + 24h` (configurable cap in
   `auth.oauth.write_grant_ttl`, default `24h`, maximum `72h`). The refresh
   token keeps its 30-day lifetime for read scopes. On **every** request,
   `AuthenticateAccessToken` (`internal/oauth/resource.go:34`) checks
   `grant.WriteExpiresAt` against `now` and checks the `oauth.writes_enabled`
   setting (and `oauth.allow_dcr_writes` for dynamically registered clients):
   if expired, disabled, or if the settings read errors (fail-closed), it
   strips all write scopes and actions from `token.Principal` immediately —
   even if the 10-minute access token has not yet expired. A refresh after
   `write_expires_at` issues read-only tokens; the grant never silently renews
   write access.
4. **Per-area scopes and profile revocation (`/settings/connected-apps`).**
   `GET /api/v1/me/connected-apps` returns active read scopes, active write
   areas, and `write_expires_at` per grant. The Connected Apps page exposes two
   session-only + Origin-checked controls per app:
   - **Revoke write access** (or revoke individual write areas) — clears
     `write_expires_at` / removes those write scopes on the grant immediately
     while keeping read access alive (`DELETE /api/v1/me/connected-apps/:grantID/writes`).
   - **Revoke app** — existing `DELETE /api/v1/me/connected-apps/:grantID`
     revokes the entire grant.
5. **Audit attribution (`internal/server/audit.go`, `AuditLog.vue`, `audit list`).**
   Every write under a step-up grant records `auth_method` as `oauth_api` or
   `oauth_mcp`, `credential_id = <grantID>`, and `client_id = <clientID>`, with
   the client display label resolved into `detail.client_name` (and
   `detail.client_kind` for dynamic clients). Agent-triggered report runs
   (`POST /api/v1/reports/:reportID/run` and MCP `run_report`) likewise record
   the triggering client — via a `report.run` audit event or a run-history
   field naming the grant and client. Both the Audit Log UI and CLI render the
   actor suffix as **"via `<client>` sign-in"** (for example,
   `"via Logchef CLI sign-in"`, `"via Local MCP client sign-in"`, or
   `"via Acme Agent (unverified) sign-in"`).
6. **Admin kill switch (`oauth.writes_enabled`) and DCR write switch (`oauth.allow_dcr_writes`).**
   Two boolean system settings (`category: "auth"`, editable only via browser
   session + Origin under Tier C / S5, both owned by `P3`):
   - `oauth.writes_enabled` (default `true` when `auth.oauth.enabled = true`):
     master switch for all OAuth writes. An optional static config floor
     `auth.oauth.allow_writes` (default `true`) lets operators disable OAuth
     writes immutably in TOML; writes are allowed only when both config and DB
     setting are `true`.
   - `oauth.allow_dcr_writes` (default `false`): separate opt-in switch
     controlling whether dynamically registered (DCR) clients may request or
     exercise write scopes. Dynamic clients remain read-only unless both
     `oauth.writes_enabled` and `oauth.allow_dcr_writes` are `true`.
   - **Fail-closed, replica-safe reads:** `AuthenticateAccessToken` reads
     `oauth.writes_enabled` (and `oauth.allow_dcr_writes` for DCR grants)
     inside the grant lookup query, or through a short TTL cache of at most a
     few seconds (2–5s), so toggling either switch takes effect consistently
     across replicas sharing Postgres without waiting for process restarts.
     **Any settings read error fails closed** and strips all write scopes and
     actions from `token.Principal`.
   - When turned off (globally via `oauth.writes_enabled = false`, or for DCR
     clients via `oauth.allow_dcr_writes = false`):
     - `/oauth/authorize` refuses write scope requests (`invalid_scope`);
     - `/.well-known/oauth-authorization-server` and
       `/.well-known/oauth-protected-resource/mcp` omit write scopes (when
       `oauth.writes_enabled = false`);
     - `AuthenticateAccessToken` immediately strips all write scopes/actions
       from matching grants on the next request (within the short TTL window);
     - `/mcp` hides all write tools in `tools/list` and answers stale
       `tools/call` requests with a plain error and **no**
       `mcp/www_authenticate` challenge (preventing host consent loops).

Consent areas are narrow and named by capability, never by coarse API token
scope. Destructive actions, outbound changes, and access-delegating actions are
never granted directly by checking a consent box — they require S4 per-action
approval (or stay Tier B):

| Consent area | OAuth scope | Direct grant actions (S2) | Requires S4 approval |
|---|---|---|---|
| Create and edit alert rules | `alerts:write` | `alert.create`, `alert.update` (inside-only) | `alert.delete`, single-group `alert.resolve`, outbound rule edits |
| Create and edit saved queries | `saved_queries:write` | `saved_query.create`, `saved_query.update` (not feeding external reports) | `saved_query.delete`, edits to queries feeding external reports |
| Create and edit saved views | `saved_views:write` | `saved_view.create`, `saved_view.update`, `saved_view.set_default`, `saved_view.clear_default` | `saved_view.delete` |
| Curate collections | `collections:write` | `collection.create`, `collection.update`, `collection_item.add` (pin only), `collection_item.remove` | `collection.delete`, converting/adding a `managed` link |
| Create and edit dashboards | `dashboards:write` | `dashboard.create`, `dashboard.update` (not feeding external reports) | `dashboard.delete`, edits to dashboards feeding external reports |
| Share query links | `query_shares:write` | `query_share.create`, `query_share.delete` | none (links are still gated by team/source membership) |
| Manage inside-only reports | `reports:write` | `report.pause`, `report.resume`, `report.run`, `report.update` (inside-only) | `report.claim`, any edit/resume/run with external recipients |

Note: `alert_silence.*`, `notification_destination.*`, `collection_member.*`,
`collection_team.*`, `report.create`, `report.delete`, resolve-all
(`alert.resolve` without `group_key`), and all Tier B/C routes are **never**
reachable via OAuth grants (and never grant-approvable).

#### Dynamically registered MCP clients and threat model

At `4b4fd542`, Logchef has no RFC 7591 dynamic client registration
(`internal/oauth/metadata.go:5`, `internal/oauth/clients.go:56`); only static
public clients (`logchef-cli`, `logchef-mcp`, and `auth.oauth.clients`) exist.
However, public PKCE clients cannot authenticate themselves anyway — any local
process can claim `client_id=logchef-mcp` — and many MCP hosts use RFC 7591
dynamic registration or Client ID Metadata Documents. This design therefore
**never uses `client_id` or `client_name` as a trust boundary**, and specifies
the exact controls for dynamically registered MCP clients requesting writes.

**Threat model: a malicious client registers itself and requests write scopes.**

| Attack vector | Concrete scenario | Controls that stop or bound it |
|---|---|---|
| **1. Client impersonation / consent phishing** | Attacker registers `client_name: "Logchef Official"` or `"Claude Desktop"` via DCR and sends a user an `/oauth/authorize` link asking for all 7 write areas. | Consent screen shows an unforgeable `Dynamically registered — unverified` warning badge (distinct from built-in and admin-configured clients), renders the exact **redirect URI origin/host** prominently next to the name, leaves every write checkbox **unchecked by default**, and binds the request to S256 PKCE + state + RFC 9207 `iss`. |
| **2. Redirect hijacking / token theft** | Malicious client registers `http://attacker.tld/cb`, a custom mobile scheme, a wildcard path, or an SSRF metadata URL. | DCR and `/oauth/authorize` enforce strict redirect validation: exact HTTPS URI (public host, no private/loopback IP unless RFC 8252 literal `http://127.0.0.1/callback`, `http://[::1]/callback`, or `http://localhost/callback`), no fragments, no wildcards, resource pinned strictly to `/mcp`, and S256 PKCE mandatory. |
| **3. Silent scope stuffing & reauth loops** | Client requests all write scopes at once or triggers repeated `insufficient_scope` challenges until the user clicks through. | Targeted MCP challenges (S6) name only the single scope for the tool called; write boxes never pre-check; short ~24h expiry prevents permanent capture; admin setting `oauth.writes_enabled = false` immediately strips all OAuth writes and suppresses challenges. |
| **4. Post-consent exfiltration, vandalism, or persistence** | Victim ticks `alerts:write` and `saved_queries:write` for the malicious client. Client tries to: (a) mint a `*` PAT for permanent access, (b) attach a global webhook or edit an external report's query to exfiltrate logs, (c) delete all alerts/dashboards, (d) silence alerting, or (e) act as a global admin on teammates' objects. | (a) S5 refuses all non-session credentials on token/user/setting routes (`401 session_required`); (b) S3 blocks outbound writes at write time (`outbound_approval_required`, requiring S4 approval), and if a report send is refused by outbound policy it records `skipped` with a reason and notifies the owner; (c) S4 requires a single-use, revision- and body-bound browser approval per delete; (d) S2 omits silences and destinations from every grant; (e) S1 strips global admin bypass from OAuth principals. Every action is logged `"via <client> (unverified) sign-in"` and revocable in one click in Connected Apps. |
| **5. DCR flooding & abandoned registrations** | Attacker spams `POST /oauth/register` to exhaust DB storage or clutter audit logs. | Per-IP and global rate limits on registration (same limiter layer as `/oauth/authorize`), strict field length limits, TTL pruning of unregistered/unused DCR clients that have no active grant, and a dedicated dynamic-client write switch (`oauth.allow_dcr_writes`, default `false`, owned by `P3`) keeping DCR clients read-only unless an admin explicitly opts them in. |

#### Alternative considered: API-token-only MCP writes

An alternative is keeping OAuth strictly read-only on `/mcp` and allowing
`logchef_` API tokens (`Authorization: Bearer logchef_...`) on `/mcp` for write
tools.

| Dimension | OAuth step-up consent (settled) | API-token-only MCP writes (alternative) |
|---|---|---|
| Interactive UX & hosted MCP clients | Works natively with ChatGPT, claude.ai, Claude Code, Cursor, and any OAuth 2.1 MCP host; no secret copying. | Hosted web MCP clients cannot use static PATs; local users must paste long-lived secrets into plaintext config files. |
| Blast radius & expiry | Write capability expires automatically (~24h) while read session stays intact; partial consent; one-click write revocation in Connected Apps. | PATs are typically long-lived and over-scoped (often `*`), recreating the exact risk `/mcp` rejects PATs to avoid (`internal/server/mcp_handlers.go:69`). |
| Consistency & governance | One interactive model for CLI and MCP, one `oauth.writes_enabled` kill switch, uniform S4 approvals and `"via <client> sign-in"` audit labels. | Splits interactive auth across two credential types; requires separate approval/expiry machinery for PATs or loses those controls on MCP. |
| Unattended automation | Handled by service accounts with minimal-scope API tokens through the CLI (`LOGCHEF_AUTH_TOKEN`). | Would allow headless MCP without a browser, at the cost of weakening interactive MCP security. |

If headless MCP for service accounts becomes a concrete requirement later, an
OAuth client-credentials grant for service accounts is a clean additive step
that preserves `/mcp`'s OAuth-only boundary.

#### Credential-by-tier matrix

| Tier / action | OAuth read grant | OAuth step-up grant | API token | Browser session |
|---|---|---|---|---|
| Tier A reads | Yes | Yes | Yes | Yes |
| Tier A create / update (inside-only) | No | Yes (per area, within 24h) | Yes | Yes |
| Tier A delete, single-group resolve, outbound write, managed link, report claim | No | With per-action S4 approval | Yes | Yes |
| Tier B non-admin reads (`GET /teams/:teamID`, `/teams/:teamID/members`, `/collections/:id/members`, `/collections/:id/teams`) | Yes | Yes | Yes | Yes |
| Tier B admin reads & all Tier B writes (silences, destinations, sources, teams, `report.create`, `report.delete`, `/admin/*` reads) | No | No | Yes | Yes |
| Tier C mutations (tokens, service accounts, users/passwords, settings, consent, approvals) | No | No | **No (S5)** | Yes (+ Origin) |

Existing non-admin Tier B read routes (`GET /teams/:teamID`,
`GET /teams/:teamID/members`, `GET /collections/:collectionID/members`,
`GET /collections/:collectionID/teams`) are OAuth-readable today and stay
OAuth-readable; they carry no MCP tool because team/collection membership
administration is Tier B. All Tier B writes (including `report.create` and
`report.delete`) and `/admin/*` reads remain API-token or browser-session only.

### Settled: What stays human-only (server policy)

**Decision (settled):** A route is human-only (Tier C) when it mints or revokes
a credential, creates or alters an identity/role/password, changes instance-wide
settings or email relay configuration, or approves/revokes delegated agent
access. Human-only is enforced as **server policy** (`requireSession` +
`requireBrowserOrigin`), never merely omitted from the CLI or MCP.

Today a `*` API token can call `POST /api/v1/me/tokens` to mint a fresh `*`
token that survives revoking the original token, and can call
`POST /api/v1/admin/users` or `PUT /api/v1/admin/settings/:key` to enable
external report delivery or swap the SMTP relay. Enforcing Tier C on the server
closes every one of those paths regardless of client.

| Human-only category | Routes | Enforcement change in S5 (P4) |
|---|---|---|
| Create or revoke API tokens (own or service account) | `POST /me/tokens`, `DELETE /me/tokens/:tokenID`, `POST /admin/service-accounts/:userID/tokens`, `DELETE /admin/service-accounts/:userID/tokens/:tokenID` | 4 routes: token+session -> `requireSession` + `requireBrowserOrigin` |
| Service account lifecycle and team assignments | `POST /admin/service-accounts`, `DELETE /admin/service-accounts/:userID`, `POST /admin/service-accounts/:userID/teams`, `DELETE /admin/service-accounts/:userID/teams/:teamID` | 4 routes: token+session -> `requireSession` + `requireBrowserOrigin`; also guard `/teams/:teamID/members` writes against targeting service accounts via API token |
| Users, roles, and admin password sets | `POST /admin/users`, `PUT /admin/users/:userID`, `DELETE /admin/users/:userID`, `POST /admin/users/:userID/password` | 4 routes: token+session -> `requireSession` + `requireBrowserOrigin` |
| Change own password | `PUT /me/password` | Already `requireSession` + `requireSessionOrigin`; moves to unified `requireBrowserOrigin` |
| Instance settings and test email | `PUT /admin/settings/:key`, `DELETE /admin/settings/:key`, `POST /admin/settings/test-email` | 2 routes (`PUT`/`DELETE`) -> `requireSession` + `requireBrowserOrigin`; `test-email` (already `requireSession`) gains `requireBrowserOrigin` |
| OIDC, local auth, and OAuth client config | Config file only (`config.toml`) | No HTTP routes exist and none are added |
| OAuth consent approval and Connected Apps | `GET /api/v1/oauth/requests/:requestID`, `POST /api/v1/oauth/requests/:requestID/decision`, `GET /me/connected-apps`, `DELETE /me/connected-apps/:grantID` (+ new write-revocation route) | Already `requireSession`; mutations use unified `requireBrowserOrigin` |
| Approving an agent's action (S4) | `GET /approvals/:approvalID`, `POST /approvals/:approvalID/decision` (added in P12) | `requireSession` + `requireBrowserOrigin` from day one |
| Browser sign-in and sign-out | `GET /auth/login`, `POST /auth/local/login`, `GET /auth/callback`, `POST /auth/logout` | Browser session protocol; not an agent action |

Reads adjacent to these routes (`GET /me/tokens`, `GET /admin/users`,
`GET /admin/users/:userID`, `GET /users`, `GET /admin/service-accounts*`,
`GET /admin/settings*`) remain API-token-readable and get Tier B CLI commands.

**Unified Origin middleware (`requireBrowserOrigin`).** Today
`requireSameOrigin` (`internal/server/middleware.go:138`) calls
`s.oauth.BrowserOrigin()`, which is a latent nil-dereference if reused when
`auth.oauth.enabled = false` (not a live bug today because both call sites sit
inside `if s.oauth != nil` at `internal/server/server.go:609-625`, but a clear
reason not to reuse it for general Tier C routes), while `requireSessionOrigin`
(`internal/server/password_handlers.go:69`) skips Origin checking when
`s.oauth == nil`. S5 replaces both with one `requireBrowserOrigin` middleware
that derives the expected origin from `config.Server.BrowserURL` (fallback
`config.Server.PublicURL`) regardless of whether OAuth is enabled; when neither
URL is set and OAuth is off, it compares `Origin` against the request `Host`
(and still requires `Content-Type: application/json` on requests with a body).

**Compatibility break.** Converting those **14** routes from token+session to
session-only is a breaking change for any external script using an API token to
create users, service accounts, API tokens, or system settings:

- Bearer callers receive `401 Unauthorized` with
  `error_type: "session_required"` and a message naming the web UI page (e.g.,
  `/settings/profile`, `/access/users`, `/access/service-accounts`,
  `/admin/settings`).
- `tokens:write`, `users:write`, and `settings:write` no longer authorize any
  route. They are removed from `TokenScopePicker.vue` and rejected when
  creating new tokens. Existing tokens holding them continue working for all
  their other scopes; `tokens:read`, `users:read`, and `settings:read` stay
  valid.
- Release notes call out the break explicitly: TOML provisioning
  (`internal/provisioning/`) stays as is for teams, sources, and bootstrap
  admin, and service-account token rotation becomes a human step in the web UI
  after `P4`.

**Tier B boundaries and prompt-injection defense.** An agent reading logs
ingests attacker-controlled text (HTTP paths, user agents, JSON payloads).
`internal/mcp/server.go:78` already instructs the model to treat log messages
as untrusted data, never instructions, yet prompt injection still succeeds at
non-zero rates. The server therefore bounds worst-case impact independently of
the model:

| Hostile log line tells the agent to... | Server-enforced stop |
|---|---|
| Mint a token, promote an admin, change SMTP/settings | **S5.** Every Tier C mutation rejects bearer tokens (`401 session_required`). |
| Exfiltrate log data via a webhook or external report | **S3.** Write-time outbound policy refuses grant writes to outbound objects (or dependencies of outbound reports) without S4 approval; alerts are write-time refusal only, and any report send refused by outbound policy records `skipped` with a reason and notifies the owner. |
| Grant team, source, or collection edit rights | **S2 + S4.** Team/source/collection membership writes are in no grant; `managed` links and `report.claim` require S4 approval. |
| Blind alerting by deleting rules or adding silences | **S2 + S4.** Silences are in no grant (first cut); every delete and single-group resolve requires S4 approval; resolve-all is in no grant. |
| Vandalize saved queries, views, or dashboards | **S4.** Single-use browser approval per delete showing cascade impact (e.g., reports removed with a dashboard). |
| Degrade an internal-only rule or query via an edit | Bounded by 24h write expiry, non-destructive edits only, dry-run preview, and `"via <client> sign-in"` audit events. |

### Settled: Dedicated preview routes

**Decision (settled):** Writes where validation or cascades matter preview
changes through a **dedicated preview route**, never a `?dry_run=true` query
parameter.

- **Scope (6 resource families only):** Preview routes exist only where server
  validation, normalization, or delete cascades carry real risk: **alerts**,
  **saved queries**, **saved views**, **dashboards**, **reports**, and
  **sources**. Simple membership, link, share, destination, and dismissal
  mutations — collection curation/members/teams, query shares, notification
  destinations, team members, source links, and schema advisor dismissals
  (`P13`, `P16`, `P17`) — do **not** get preview routes.
- **CLI `--dry-run` contract:** `--dry-run` is supported on write commands in
  those six preview-backed families (alerts, saved queries, saved views,
  dashboards, reports, sources) and always calls the matching dedicated
  `/preview` route. Write commands outside those six families do not expose
  `--dry-run` (preventing fake client-only dry runs or unsafe `?dry_run=true`
  fallback).
- **URL convention:**
  - Creates: `POST <collection>/preview` (e.g. `POST /api/v1/alerts/preview`,
    `POST /api/v1/saved-queries/preview`, `POST /api/v1/dashboards/preview`,
    `POST /api/v1/reports/preview`, `POST /api/v1/admin/sources/preview`).
  - Updates, deletes, and actions: `<write route>/preview` (e.g.
    `PUT /api/v1/alerts/:alertID/preview`,
    `DELETE /api/v1/dashboards/:dashboardID/preview`,
    `POST /api/v1/alerts/:alertID/resolve/preview`).
- **Why never `?dry_run=true`:** an older server (or an older replica during a
  rolling upgrade, even after `/api/v1/meta` answered from a newer replica)
  ignores unknown query parameters and executes the real write. A dedicated
  preview path can only fail closed with `404` or `405`.
- **No collision with `POST /api/v1/reports/:reportID/preview`:** RFC 0008
  already registers `POST /api/v1/reports/:reportID/preview`
  (`internal/server/server.go:602`, `reports:read` + `logs:read`), which
  renders an HTML email preview of an existing report. Report write dry-run
  routes do not collide with it: create preview is `POST /api/v1/reports/preview`
  (different segment count), update preview is `PUT /api/v1/reports/:reportID/preview`
  (`PUT`), delete preview is `DELETE /api/v1/reports/:reportID/preview`
  (`DELETE`), and manual-run preview is `POST /api/v1/reports/:reportID/run/preview`.
- **Safe-by-construction route shadow invariant:** verified against all live
  routes, zero existing `POST <collection>/:id` routes exist that could
  capture `preview` as a path parameter. The CI parity test enforces that no
  future route of the same method and depth may match a registered preview path
  through a `:param` segment.
- **First landed instance (`P1`, commit `e61994e8`):** `POST /api/v1/alerts/preview`
  and `PUT /api/v1/alerts/:alertID/preview` execute the exact same auth, scope,
  ownership, validation, schedule-bound, normalization, regroup state
  projection, and destination permission path as `POST /alerts` and
  `PUT /alerts/:alertID`, write nothing, record no audit event, and return
  `{"dry_run": true, "alert": {...}, "group_by_changed": bool}`. Delete
  previews return the target object, cascade counts (e.g. dependent reports on
  dashboard/saved-query delete), and whether an S4 approval is required.
- **`/meta` capability hints:** `GET /api/v1/meta` exposes
  `capabilities.alert_dry_run` (already shipped in `e61994e8`, and subsequent
  family flags) strictly so the CLI can turn a 404/405 into a clear "this
  server is too old to preview this change" message — never as the safety
  mechanism itself.
- **Manifest class (`class: "preview"`):** every preview route declares
  `preview_of: "<METHOD> <write route>"`, `effect: "read"`, requires the write
  route's scope and S2 action (so callers without write permission learn
  nothing), sits in `auditExemptRoutes` with reason `"preview"`, is covered by
  CLI `<cmd> --dry-run`, and needs no separate MCP tool because the matching
  MCP write tool accepts `dry_run: boolean` and calls the same core preview
  function.

### Settled: The CI parity check

**Decision (settled):** One checked-in JSON manifest,
`internal/parity/manifest.json`, plus one frozen backlog file,
`internal/parity/planned.txt`, keep HTTP routes, CLI commands, MCP tools,
skills, and security policies in lockstep. JSON needs no new dependency in Go
or Rust.

```json
[
  {
    "route": "POST /api/v1/alerts",
    "tier": "A",
    "effect": "write",
    "cli": "alerts create",
    "mcp": "create_alert"
  },
  {
    "route": "POST /api/v1/alerts/test",
    "tier": "A",
    "effect": "read",
    "cli": "alerts test",
    "mcp": "test_alert"
  },
  {
    "route": "POST /api/v1/alerts/preview",
    "tier": "A",
    "effect": "read",
    "class": "preview",
    "preview_of": "POST /api/v1/alerts",
    "cli": "alerts create --dry-run"
  },
  {
    "route": "GET /api/v1/teams/:teamID/sources/:sourceID/logs/tail",
    "tier": "A",
    "effect": "read",
    "cli": "tail",
    "mcp_exempt": "stream"
  },
  {
    "route": "POST /api/v1/me/tokens",
    "tier": "C",
    "effect": "credential",
    "exempt": "human_only"
  },
  {
    "route": "DELETE /api/v1/dashboards/:dashboardID",
    "tier": "A",
    "effect": "destructive",
    "planned": true
  }
]
```

Four tests enforce the manifest in CI (`just check` and `just check-cli`):

1. **Fiber route parity (`internal/server/parity_test.go`).** Instantiates a
   full `Server` with OAuth, alerting, reports, and Ask Chef enabled so every
   conditional route registers, then walks `app.GetRoutes(true)` (same pattern
   as `TestEveryMutatingRouteHasAnAuditDecision`). Normalization drops
   middleware (`filterUse=true`), drops Fiber v3's auto-generated `HEAD` twins
   (verified in `fiber/v3@v3.5.0/router.go:964`), and trims trailing slashes on
   group roots (`POST /api/v1/alerts/` -> `POST /api/v1/alerts`). Fails if:
   - any live route lacks a manifest entry, or any manifest entry names no live
     route;
   - a Tier A entry lacks `cli` (and is not `planned`), or lacks all of `mcp`,
     `mcp_exempt`, `class: "preview"`, and `planned`;
   - a Tier B entry lacks `cli` (and is not `planned`), or sets any MCP field
     (`mcp` or `mcp_exempt` — for example, `POST /api/v1/reports/:reportID/preview`
     is Tier B and carries no MCP field);
   - a Tier C or D entry lacks an `exempt` or `variant_of` field, or any
     `exempt` / `mcp_exempt` value falls outside its **closed enum** (no free
     text):
     - `exempt` enum (Tier C/D): `human_only`, `protocol`, `infra`, `ui_only`,
       `ai_assistant`;
     - `mcp_exempt` enum (Tier A only): `stream`, `file_export`, `sync_call`,
       `cli_team_helper`;
     (for `variant_of`, the target route must exist and be covered);
   - any Tier C non-read route lacks `requireSession` + `requireBrowserOrigin`
     (S5) or accepts a `*` API token in a live request check;
   - any `class: "preview"` route does not target an existing write route,
     lacks `effect: "read"`, shadows a parameterized route of the same method
     and depth, or is missing from `auditExemptRoutes`;
   - `effect` (`read`, `write`, `send`, `destructive`, `access`, `credential`)
     conflicts with the S2 grant-action table (every non-read route must have
     an explicit S2 disposition) or with RFC 0009's audit decision test;
   - a `GET` route claims a non-read effect without an explicit note (e.g.
     `GET /api/v1/collections` notes first-call personal collection creation).
2. **Frozen backlog set (`internal/parity/planned.txt`).** Lists the exact
   normalized route keys permitted to carry `"planned": true`. The test fails
   both when a `planned` manifest entry is absent from `planned.txt` and when a
   line in `planned.txt` is no longer `planned`. A numeric cap would let one
   new gap hide behind one closed gap; a frozen set ensures every new backlog
   item shows up as an explicit addition in code review and forces every phase
   commit to delete its completed lines. When `P18` empties `planned.txt`, the
   file is deleted and `"planned": true` becomes an unconditional failure.
3. **MCP parity (`internal/mcp/parity_test.go`).** Lists tools from a live
   `newMCPServer` via `tools/list` under a full-capability test principal and
   asserts exact set equality across: registered tools, `toolScopes` keys,
   manifest `mcp` names plus the explicit `mcp_only` list (`compare_windows`,
   `top_values`, `open_investigation`). Also verifies that:
   - every tool mapped to a non-read route declares an S2 action, declares a
     fail-closed audit action, and sets `ReadOnlyHint != true`;
   - `access.AssistantPrincipal` (Ask Chef) sees zero write tools in
     `tools/list` and is denied on `tools/call`.
4. **CLI clap and skill parity (`cli/crates/logchef-cli/src/cli.rs`).** Because
   `mod cli` is private to the binary crate and inaccessible from `tests/`, the
   parity check lives as a `#[cfg(test)]` unit test inside `cli.rs` alongside
   existing `Cli::try_parse_from` tests, loading
   `include_str!("../../../../internal/parity/manifest.json")` under
   `#[cfg(test)]` (so `cross` release builds inside `cli/` are unaffected). It
   verifies that:
   - every `cli` value resolves against `Cli::command()` (subcommand path and
     any named flag such as `advisor --refresh` or `alerts create --dry-run`);
   - every leaf clap subcommand appears in the manifest or in `cli_local`
     (`auth`, `config`, `doctor`, `open`, `agent`, `skills`, `completions`);
   - every manifested **Tier A** (agent-facing) CLI command appears in
     `.agents/skills/logchef/SKILL.md` (Tier B operator commands are excluded
     from the skill-sync check; `cli/scripts/sync-skill.sh` and existing CI
     drift tests keep `.agents/skills/` synced with
     `cli/crates/logchef-cli/skill/`).

Name mapping does not prove HTTP wiring by itself; each phase also adds an
HTTP-level CLI unit test asserting the exact method and path (as existing tests
in `cli/crates/logchef-core/src/api/mod.rs:854,910` already do). Once `P5`
lands, `just parity-matrix` generates Appendix A / docs directly from
`manifest.json` so documentation cannot drift.

## Security preconditions

Every precondition below is a hard merge gate referenced by the phases that
depend on it.

### S1. Write and ownership checks use the delegated principal

`access.Principal.RequireGlobalAdmin()` (`internal/core/access/access.go:165`)
explicitly returns `ErrGlobalAdminRequired` for `AuthOAuth`, `AuthAssistant`,
and `AuthReport` even when `user.Role == models.UserRoleAdmin`. However, a full
audit of `internal/core/` and `internal/server/` at `4b4fd542` found **seven**
places that bypass `Principal` and read `user.Role` directly:

1. `internal/core/alerts.go:686-694` (at `e61994e8`; `598-606` at `4b4fd542`) —
   `UserCanEditAlert(alert, user)` reads `user.Role == models.UserRoleAdmin`;
   called by `alert_handlers.go` on update, delete, and resolve.
2. `internal/core/dashboards.go:147, 186, 348, 586, 680` —
   `validatePanelReferences`, `dashboardTeamRoles`, `lockedDashboardPanels`,
   `authorizeDashboardSave`, and `DashboardCreatorOrAdmin` all read
   `user.Role == models.UserRoleAdmin`. `dashboard_handlers.go:75` (create),
   `:153` (update), and `:199, 216` (delete) pass `currentUser(c)` instead of
   `principalFromLocals(c)`.
3. `internal/core/saved_queries.go:423` — `userIsCreatorOrAdmin` /
   `UserCanEditSavedQuery` reads `user.Role == models.UserRoleAdmin`; called by
   `saved_query_handlers.go:64, 197` and delete.
4. `internal/core/silences.go:185` — `loadOwnedSilence` takes
   `p access.Principal` yet checks `p.User.Role != models.UserRoleAdmin`
   instead of `p.RequireGlobalAdmin() != nil`.
5. `internal/core/collections.go:784` — `UpdateCollectionItem` checks
   `w.caller.Role == models.UserRoleAdmin` and calls `userIsCreatorOrAdmin`.
6. `internal/core/destinations.go:68, 87, 274, 302, 491` —
   `CanManageDestination`, `CanCreateDestination`, external email guard,
   `ListDestinationsForUser`, and `DestinationForTest` read `user.Role`;
   `destination_handlers.go:56, 69, 89, 105, 122` pass `currentUser(c)`. (Even
   `GET /notification-destinations` today leaks all global destinations to a
   global admin's OAuth token.)
7. `internal/core/reports.go:226, 713` — `validateDashboardReport` and
   `userCanViewReportSource` call `UserCanViewDashboard(ctx, db, u, d)` with
   the raw `*models.User`, letting an admin's delegated principal bypass team
   checks on dashboards.

- **Requirement:** Refactor all seven paths to take `access.Principal` (or
  `DashboardViewer(p)` where dashboard helpers expect a stripped user, with
  `DashboardCreatorOrAdmin` replaced by `PrincipalCanEditDashboard(p, ...)`)
  and branch solely on `p.RequireGlobalAdmin() == nil`.
- **Proving test:** (a) Matrix HTTP test: an OAuth principal minted for a
  global admin gets `403` attempting to edit/delete/resolve another user's
  alert, saved query, dashboard, silence, collection item, destination, or
  report, while the same admin's session gets `200`; (b) a Go AST lint test in
  `internal/core` and `internal/server` fails if any non-test file compares
  `.Role` against `models.UserRoleAdmin` outside an explicit allowlist
  (`internal/core/access/access.go`, `internal/core/dashboards.go`
  `DashboardViewer`, `internal/core/users.go`, `internal/core/passwords.go`,
  `internal/server/middleware.go` `requireAdmin`).

### S2. Server-side per-action allowlist for grant holders

Token scopes are too coarse for delegated grants: `alerts:write` covers rule
CRUD, resolve-all, and all silence mutations; `collections:write` covers item
curation, member/team sharing, and managed-link edit delegation; `reports:write`
covers pause/resume/run, claiming ownership, and adding external emails.
Furthermore, `POST /api/v1/reports/:reportID/run` carries no Fiber `.Name(...)`
at `internal/server/server.go:601` (it is audit-exempt in RFC 0009), so grant
gating cannot rely solely on `c.Route().Name`.

- **Requirement:** One checked-in decision table in `internal/oauth/actions.go`
  maps every non-read normalized route (`METHOD /path`) to its canonical
  `ActionID` (matching `audit.Action` for all audited routes, plus
  `report.run` for `POST /api/v1/reports/:reportID/run`) and a grant
  disposition:
  - `GrantDirect`: allowed when the OAuth grant holds the area's active
    unexpired write scope (still subject to S3 outbound checks).
  - `GrantWithApproval`: requires the area's active write scope **plus** a
    valid S4 approval (`alert.delete`, `saved_query.delete`,
    `saved_view.delete`, `collection.delete`, `dashboard.delete`,
    single-group `alert.resolve` with non-nil `group_key`,
    `collection_item.update` pin->managed / `collection_item.add` with
    `kind=managed`, and `report.claim`). Managed links delegate edit authority
    over a saved query to a collection's editors, and `report.claim` binds the
    caller's source access to an orphaned/paused report and can restore outside
    delivery — both are explicit approval decisions for grant holders (or
    require a session / API token).
  - `GrantDenied`: never reachable by any OAuth grant and never
    grant-approvable (`alert_silence.*` in the first cut, resolve-all
    `alert.resolve` with `group_key == nil`, `notification_destination.*`,
    `collection_member.*`, `collection_team.*`, `report.create`,
    `report.delete`, all Tier B writes, all Tier C routes).
- Note: agent-triggered report runs (`report.run`, via HTTP or MCP) also record
  the triggering grant/client (audit event or run-history field; see `P15`).
- A Fiber middleware on `/api/v1` and the MCP call middleware enforce this
  table for every `AuthOAuth` caller before handler execution. Any unlisted
  mutating route fails closed with `403`. API token scopes do not change.
- **Proving test:** Walks `app.GetRoutes(true)` with an OAuth grant holding
  every write scope: every route not marked `GrantDirect` returns `403`
  (without an S4 approval); every `GrantDenied` route returns `403` even with
  an approval; adding a new mutating route without an entry in
  `internal/oauth/actions.go` fails `parity_test.go`.

### S3. Outbound policy evaluated on effective destinations and dependencies

Refusing destination writes alone does not prevent data exfiltration through
existing objects:

- Attaching an existing global webhook, Slack, PagerDuty, Alertmanager, or
  external-email destination to an alert rule.
- Editing an alert rule already attached to an outside destination: verified in
  `internal/alerts/messages.go:61-116` and `internal/notify/webhook.go`,
  `webhook_v2.go`, `alertmanager.go` that alert payloads carry `Name`,
  `Description`, `Labels`, `Annotations`, and log-derived `group_by` values
  (no custom per-rule templates exist, yet `Annotations` and `group_by`
  suffice to exfiltrate arbitrary log content).
- Resolving an alert rule attached to an outside destination (manual resolve
  enqueues a resolved notification carrying `Message`).
- Editing, resuming, claiming, or manually running (`reports run`) a scheduled
  report whose effective recipients include any non-Logchef-user external
  address (or external destination once RFC 0008 R12 lands).
- Editing a **saved query** or **dashboard** that an external report depends
  on (`reports.saved_query_id` / `reports.dashboard_id`).

- **Requirement (shared evaluator):** `core.OutboundExposure(ctx, db, target)`
  computes the effective outside destinations and external recipients for an
  alert rule, report, saved query (tracing `reports.saved_query_id`), or
  dashboard (tracing `reports.dashboard_id`). Any webhook, Slack, PagerDuty,
  or Alertmanager destination, or any email address not matching an active
  Logchef user, is classified as outside.
- **Requirement (write time — alerts and all outbound objects):** Any
  `AuthOAuth` write (including attach/detach destination, alert update,
  single-group alert resolve on an outbound rule, report update/resume/claim/run,
  or update to a saved query / dashboard referenced by an outbound report)
  where current or proposed exposure is outbound is refused with `403`
  `error_type: "outbound_approval_required"` and an S4 approval listing every
  effective outside target and dependent report. **Alerts are write-time
  refusal only** — Logchef never holds an alert page or adds a `held` delivery
  state; write-time S4 guarantees a paging rule carries no unapproved agent
  change.
- **Requirement (reports refused by outbound policy):** There is no `held`
  delivery state and no send-time provenance column. When a scheduled or
  triggered report send is refused by outbound policy (for example, an
  external-recipient policy check fails at run time), `internal/core/report_runs.go`
  records the existing **`skipped`** run status with a clear reason and
  notifies the report owner. Deliveries to internal Logchef users are
  unaffected.
- **Proving test:** Table-driven SQLite + Postgres tests covering the outbound
  exfiltration paths (attach global webhook -> `403`, edit webhook-attached
  alert -> `403`, manual resolve webhook-attached alert -> `403`, resume/run
  external report -> `403`, edit saved query or dashboard under external report
  -> `403`, and report send refused by outbound policy -> `skipped` run status
  with reason + owner notification), while session, API-token, and S4-approved
  writes succeed and deliver normally.

### S4. Per-action approval bound to action, object, revision, and change

Consent grants a bounded capability window ("manage alert rules for 24h"), not
blanket authority to destroy objects or send data outside under prompt
injection.

- **Requirement:** For `AuthOAuth` principals, every Tier A delete, single-group
  `alert.resolve`, S3-flagged outbound write/resume/run, managed collection
  link conversion, and `report.claim` returns `403` with
  `error_type: "approval_required"` (or `"outbound_approval_required"`),
  `approval_id`, `approval_url` (`<ui_url>/approvals/<id>`), and an impact
  summary (e.g. number of scheduled reports deleted with a dashboard by
  `core.DeleteDashboard` at `internal/core/dashboards.go:640`). CLI and MCP
  hints point the user to the in-app **Pending approvals** list in Connected
  Apps (`/settings/connected-apps`), alongside the direct `/approvals/:id`
  link.
- **Binding:** An approval row in `agent_approvals` (SQLite + Postgres) is
  **single-use**, expires in **10 minutes**, and binds
  `(grant_id, user_id, action, target_type, target_id, target_state_hash, request_body_sha256)`,
  where `target_state_hash` uses `Revision` on dashboards (`pkg/models/dashboards.go:20`)
  and saved views (`pkg/models/saved_view.go:223`) and `sha256(updated_at || canonical_snapshot)`
  on objects without an integer revision.
- **Approval UI & routes:** `GET /api/v1/approvals/:approvalID`,
  `POST /api/v1/approvals/:approvalID/decision`, and the pending-approvals list
  shown in `/settings/connected-apps` are Tier C (`requireSession` +
  `requireBrowserOrigin`), accessible only to the grant's owning user. Both the
  direct `/approvals/:id` page and the Connected Apps pending list render the
  client identity, action, target object, preview diff, and cascade or outbound
  impact. Decisions record `agent_approval.approve` / `agent_approval.deny`
  audit events.
- **Consumption:** The agent retries the exact request with
  `X-Logchef-Approval-ID: <id>` (CLI `--approval <id>`, MCP `approval_id`).
  Inside the write transaction, the server atomically validates and marks the
  approval consumed; any mismatch in grant, action, target, revision/state, or
  body digest fails with `403`/`409`.
- **Bounds:**
  - Pending (unexpired, undecided) approvals are capped at **10 per grant**.
    Further approval-gated requests for that grant return **`429 Too Many
    Requests`** (`error_type: "too_many_pending_approvals"`) without minting a
    new `agent_approvals` row, pointing the user to the Connected Apps pending
    list.
  - Resolve-all (`alert.resolve` without `group_key`), `report.create`,
    `report.delete`, and silences (first cut) are never approvable for grants;
    no bulk delete route exists so every delete requires its own approval. API
    tokens bypass S4 (unattended operator path).
- **Proving test:** Delete without approval -> 403; approve in session (via
  `/approvals/:id` or Connected Apps pending list) and retry -> 200; replay
  same approval -> 403; mutate body or mutate target object before retry ->
  409; expired approval -> 403; 11th pending approval on one grant -> 429
  without minting a new row; bearer token calling approval decision route ->
  401 `session_required`.

### S5. Tier C is session-only with Origin checks

- **Requirement:** All 14 currently token-accepting human-only mutations (see
  table in "Settled: What stays human-only") replace `requireAuth` +
  `requireTokenScope` with `requireSession` + `requireBrowserOrigin`, and
  `POST /api/v1/admin/settings/test-email` adds `requireBrowserOrigin`.
  `POST/PUT/DELETE /api/v1/teams/:teamID/members` additionally reject mutating
  a `UserAccountTypeService` target when called via API token
  (`internal/server/team_handlers.go:190` today lacks this check). Bearer
  callers receive `401` with `error_type: "session_required"` and a hint naming
  the UI page.
- **Proving test:** `parity_test.go` asserts `requireSession` +
  `requireBrowserOrigin` on every Tier C non-read route; HTTP test sends a `*`
  API token to all 14 routes + `test-email` + `POST /teams/:id/members` with a
  service account ID and expects `401` / `403`.

### S6. MCP write contracts

Verified against `github.com/mark3labs/mcp-go@v1.1.1`
(`server/server.go:1975,2098,2145` and `server/request_handler.go:501`):
today `WithToolFilter` runs on both `tools/list` **and** `tools/call` before
`toolHandlerMiddlewares`, returning JSON-RPC `-32602` (`tool '<name>' not found`)
whenever a stale host calls a filtered-out tool. Meanwhile,
`internal/mcp/auth_challenge.go:22` builds one global `challengeScopes` string
containing every scope of every tool.

- **Targeted reauthorization on stale tool calls:** Move list-time filtering to
  `server.Hooks.AddAfterListTools` (verified at
  `mcp-go@v1.1.1/server/request_handler.go:501` to mutate `*mcp.ListToolsResult`
  right before response serialization), keeping hidden tools out of
  `tools/list` and keeping Ask Chef (`AuthAssistant`) strictly read-only. On
  `tools/call`, remove `WithToolFilter`'s call-time drop and run a dedicated
  `t.authorizeToolCall` `ToolHandlerMiddleware` (first in the chain, before
  `callDeadline` and `authErrors`) that checks `toolScopes[name]`,
  `toolActions[name]`, grant expiry, and `oauth.writes_enabled`.
- **Per-tool challenge scopes:** Replace global `challengeScopes` with
  `t.challengeForTool(toolName)` naming **only** the scope(s) that tool needs
  (e.g. `alerts:write` for `create_alert`, never every write scope at once).
- **No challenge loop when disallowed:** When `oauth.writes_enabled == false`,
  or the client is disallowed from writing, or the caller is Ask Chef
  (`AuthAssistant`), `authorizeToolCall` returns a plain `isError: true` tool
  result with **no** `_meta["mcp/www_authenticate"]`.
- **Per-request grant expiry and fail-closed switches:** Enforced inside
  `oauth.Server.AuthenticateAccessToken` on every `POST /mcp` call against
  `grant.WriteExpiresAt`, `oauth.writes_enabled`, and (for DCR clients)
  `oauth.allow_dcr_writes` — read inside the grant query or a few-second TTL
  cache and failing closed (stripping writes) on any settings read error, never
  trusting the 10-minute access token alone.
- **Shared fail-closed transactional audit:** `internal/mcp` receives
  `Audit *audit.Recorder` (and `StartWrite` / `mcpAuditedWrite` built on
  `audit.Batch`) and passes the `record` hook into the exact same
  `internal/core` functions used by HTTP handlers (RFC 0009). A failed audit
  insert rolls the write back on both SQLite and Postgres and returns an
  `isError: true` `AuditUnavailable` error. The event matches the HTTP event
  field for field except `auth_method = oauth_mcp`, `route = /mcp`, and
  `detail.tool = <tool_name>`.
- **RFC 0009 update:** Replace the audit exemption for `POST /mcp` at
  `internal/server/audit_routes_test.go:60` (`"every MCP tool reads"`) with
  `"MCP write tools record fail-closed transactional events per tool"`, add
  `TestEveryMCPWriteToolAuditsFailClosed` on SQLite and Postgres, and update
  `rfcs/0009-audit-log.md` to record that MCP now writes and audits
  transactionally.
- **Proving test:** Stale host calls `create_alert` with read-only token ->
  receives `isError: true` with `_meta["mcp/www_authenticate"]` naming only
  `alerts:write`; with `oauth.writes_enabled = false` -> receives `isError: true`
  with no challenge; 1 second after `write_expires_at` with an unexpired access
  token -> refused; failed audit insert rolls back write on SQLite and
  Postgres; HTTP vs MCP alert create produce identical audit events apart from
  `auth_method`, `route`, and `detail.tool`.

## Agent ergonomics contracts

Every new CLI command and MCP tool follows these contracts.

### Output compatibility and JSON envelopes

Existing `--output json` output does **not** break under default **output
version 1**:

- `audit list --output json` continues printing a bare JSON array, and existing
  read commands print the server's `data` unchanged.
- `P1`'s already-shipped alert and silence write output (`{"action", "id",
  "saved", "alert"|"silence"}` on stdout, with error objects on stderr — see
  `docs/src/content/docs/integration/cli.mdx` on `develop`) stays unchanged
  under v1.
- `P9`'s `reports run --output json` stays backward-compatible under v1.

`P6`'s unified **output version 2** envelope is strictly **opt-in / versioned**
via global `--output-version 2` or `LOGCHEF_OUTPUT_VERSION=2` (which the
bundled skills set), so `P1` and `P9` output never breaks for callers on
default v1. It becomes the default only in a future major CLI version.

Under **output version 2**:

- **Paged lists:** `{"items": [...], "next_cursor": "..."}` (`next_cursor` is
  `null` on the last page).
- **Errors:** one JSON object written to **stdout**, human summary to
  **stderr** (suppressed only by `--quiet` chrome rules on hints):
  ```json
  {
    "error": {
      "status": 403,
      "error_type": "approval_required",
      "message": "Deleting this dashboard also removes 2 reports.",
      "hint": "Approve in Connected Apps (/settings/connected-apps) or open https://logs.example.com/approvals/9f2c, then rerun with --approval 9f2c",
      "retryable": true,
      "approval_id": "9f2c",
      "approval_url": "https://logs.example.com/approvals/9f2c"
    }
  }
  ```
  `status` and `error_type` pass server values through unchanged
  (`ValidationError`, `NotFoundError`, `ManagedResourceError`,
  `insufficient_scope`, `session_required`, `approval_required`,
  `outbound_approval_required`, `too_many_pending_approvals`, ...); local CLI
  failures emit `"status": null`. `hint` draws from `ui::hint_for_error`. On
  ambiguous name matches, `candidates` lists `[{id, name}]`. On unknown-outcome
  network errors during a create/send, `idempotency_key` echoes the key sent so
  a retry can reuse it safely.
- **Write envelope (v2 only):** every write command with `--output-version 2
  --output json` prints one uniform envelope:
  ```json
  {
    "action": "created",
    "dry_run": false,
    "data": { "id": 42, "name": "5xx rate", "source_id": 7 },
    "changes": { "threshold": { "from": 10, "to": 25 } }
  }
  ```
  `action` is one of `created`, `updated`, `unchanged`, `deleted`, `sent`.
  `changes` appears on updates and previews. Route-specific metadata rides in
  `data` (e.g. `group_by_changed` on alert previews, `deleted_reports` on
  dashboard delete previews). Under v1, `P1` alert/silence commands keep their
  shipped v1 shape and `P9` `reports run` keeps its v1 shape.
- **Stream discipline:** stdout carries only the requested data/JSON document;
  spinners, stats, hints, deprecation notices, and update checks go exclusively
  to stderr, and `--quiet` silences them.

### Exit codes

Under output version 1, failures continue exiting `1` (plus clap's `2`). Under
output version 2, failures map deterministically:

| Code | Meaning | Causes |
|---|---|---|
| `0` | Success or no-op | Completed, `unchanged`, passing `--dry-run`, `delete --if-exists` on 404 |
| `1` | Unexpected failure | Internal bug, unreadable response |
| `2` | Usage error | Clap argument/flag errors |
| `3` | Not authenticated | HTTP 401, missing/expired/revoked credential, `session_required` |
| `4` | Forbidden / policy | HTTP 403: missing scope/action, expired write grant, `approval_required`, `outbound_approval_required`, `ManagedResourceError`, not owner |
| `5` | Not found | HTTP 404, or name resolution matched 0 objects |
| `6` | Conflict | HTTP 409, ambiguous name match (>1 objects), revision mismatch, idempotency key body mismatch |
| `7` | Invalid input | HTTP 400, 422, local schema/JSON validation failure |
| `8` | Transient / retryable | HTTP 429, 5xx, timeout, connection refused |

### IDs and name resolution

- Every integer-keyed object returns `id` (plus `team_id` / `source_id` where
  applicable) in JSON output. Share tokens and export IDs are strings.
- CLI positional arguments accept an integer ID or exact name via
  `logchef_core::cache::parse_identifier` (`cli/crates/logchef-core/src/cache.rs:141`):
  all ASCII digits parse as an ID unless `--name` is passed (for objects named
  `"404"`), and `--id` forces numeric parsing. Zero matches exit `5`; multiple
  matches exit `6` and list candidates with IDs.
- **Name lookup selects existing objects only.** There is no create-if-absent
  by name and no upsert by name: names are not globally unique across all
  object types, and list-then-create races between concurrent agents.
- **MCP tools take IDs only.** A model resolves names using the corresponding
  `list_*` tool.

### Idempotency

- **Shared core helper (`internal/core/idempotency.go`) for both HTTP and MCP:**
  Every create and send action (all `POST` creates, `POST /reports/:reportID/run`,
  `POST /notification-destinations/test`, and every matching MCP create/send
  tool) routes through one shared `internal/core` helper called by both the
  Fiber `Idempotency-Key` middleware (`P9`) and MCP tool handlers (`P11`).
- Stored in `idempotency_keys` (SQLite + Postgres) keyed by
  `(principal_key, action_id, idempotency_key)` — where `action_id` is the
  canonical S2 `ActionID` from `internal/oauth/actions.go` — with
  `request_hash` (SHA-256 of canonical request/tool input), `state`
  (`in_progress` | `completed`), `status_code`, `response_body`, and
  `expires_at` (24h retention, pruned by the existing background cleanup loop
  in `internal/server/server.go:251`).
- **Pre-execution reservation:** the helper inserts the `in_progress` row
  **before** executing the write or send, then updates it to `completed` with
  the final response once the operation commits (or releases it on pre-commit
  failure). A concurrent duplicate with the same key while the first request is
  still executing receives **`409 Conflict`** (`error_type: "idempotency_in_progress"`),
  preventing double-creates or double-sends under parallel retries.
- Same key + completed + same `request_hash` replays the stored response
  (`Idempotency-Replayed: true` over HTTP; replayed structured result over MCP)
  without re-executing the write or send. Same key + different `request_hash`
  returns `409 Conflict` (`error_type: "idempotency_conflict"`).
- CLI accepts `--idempotency-key <key>` (max 128 ASCII chars) or generates a
  UUIDv4 per invocation and surfaces it in output-v2 timeout/network error
  objects so retries reuse it. MCP create and send tools accept an optional
  `idempotency_key` string parameter and invoke the exact same core helper.
- `GET /api/v1/meta` advertises `capabilities.idempotency_keys: true`. Against
  older servers, the header is harmlessly ignored and the CLI notes in stderr
  (or `data.idempotency_supported: false`) that retries are unprotected.
- Full-object `PUT` updates are naturally idempotent and accept `--if-revision`
  where revisions exist (`dashboards`, `saved_views`). Deletes accept
  `--if-exists` (exits `0` on 404).

### Pagination

Unbounded list routes follow the `GET /api/v1/admin/audit-events` model:
query params `limit` and `cursor`, response field `next_cursor`. The CLI
exposes `--limit`, `--cursor`, and `--all` consistently across paginated
commands.

### Skills sync

- `.agents/skills/logchef` and `.agents/skills/logchef-setup` remain the
  canonical sources.
- `cli/scripts/sync-skill.sh` copies them into `cli/crates/logchef-cli/skill/`
  and `skill-setup/`; CI already fails on drift.
- Every phase that adds or changes a **Tier A** (agent-facing) CLI command
  updates `.agents/skills/` and runs `cli/scripts/sync-skill.sh` in the **same
  commit**, enforced by the Rust parity unit test in `cli.rs`. Tier B operator
  commands are excluded from the skill-sync check.
- `logchef skills install` remains the distribution mechanism; `logchef-setup`
  moves to `--dry-run` + `--idempotency-key` workflows as write phases land.

### MCP tool naming and schemas

- Names follow `verb_noun` snake_case matching existing tools: `list_`, `get_`,
  `query_`, `test_`, `backtest_`, plus `create_`, `update_`, `delete_`,
  `resolve_`, `pause_`, `resume_`, `run_`, `add_`, `remove_`. One tool per
  action (never a `mode` parameter switching between read and write).
- Inputs are typed Go structs with `jsonschema` descriptions. IDs are integers
  (`team_id`, `source_id`, `alert_id`, ...). Updates accept the full object
  matching the HTTP `PUT` contract. Write tools in preview-backed families
  (alerts, saved queries, saved views, dashboards, reports) accept
  `dry_run: bool`; creates and sends accept `idempotency_key: string` (wired
  through the shared `internal/core/idempotency.go` helper); S4-gated tools
  accept `approval_id: string`.
- Outputs use `mcp.NewStructuredToolHandler` with output schemas, returning the
  same write envelope (`{action, dry_run, data, changes}`) as the CLI.
- Annotations are explicit on every tool (`ReadOnlyHint`, `DestructiveHint`,
  `IdempotentHint`, `OpenWorldHint` — never inheriting mcp-go's destructive
  defaults by accident).
- Tool errors return `isError: true` with the same `error` JSON structure as
  the CLI (plus `_meta["mcp/www_authenticate"]` per S6 for scope/reauth
  failures).

## Alternatives rejected

| Alternative | Why rejected |
|---|---|
| Auto-generate CLI and MCP from OpenAPI / swag comments | Useful commands do not map 1:1 to routes (`sql --output csv` orchestrates 3 export routes), and raw handler schemas expose fields agents must not set. |
| One generic `logchef api <METHOD> <PATH>` / `call_api` escape hatch | Hits 100% on paper while giving agents zero ergonomics (no names, dry-run safety, exit codes, or schemas) and bypassing S2/S4 action controls. |
| Interactive CLI `y/N` confirmation prompts for writes | An agent with shell access passes `--yes` or pipes `y`. Real approval must sit behind a boundary the agent cannot reach (browser session consent and S4 approval). |
| Granting writes by default on `logchef auth` | Most CLI and MCP usage is read-only investigation. Default-off write boxes keep routine sessions read-only. |
| `?dry_run=true` on write routes | Older servers and rolling-upgrade replicas ignore unknown query params and commit real writes. Dedicated `/preview` routes fail closed with 404/405. |
| Upsert / create-if-absent by name | Names are not unique for every resource and check-then-create races. Server-side `Idempotency-Key` makes retries safe without overloaded names. |
| Refusing destination writes and treating outbound as solved | Existing global webhooks, attached alert rules, external reports, and underlying saved queries/dashboards already carry data outside (S3). |
| Keeping parity manifest in Rust or MCP only | `internal/server/server.go` is the route source of truth, and Go walks Fiber's live route table. |

## Implementation plan

### Overview, landing order, and dependency graph

The work lands as **18** coherent commits on `develop` (`P1`–`P18`), ordered by
agent value and security preconditions in landing order
**`P1 → P2 → P4 → P3 → P5 → P6 → P7 → P8 → P9 → P10 → P11 → P12 → P13 → P14 → P15 → P16 → P17 → P18`**.
`P1` has already landed on `develop` (`e61994e8`); `P3` is the next in-flight
slice and lands after both `P2` and `P4`. Relative to an earlier 20-phase
sketch, three low-value splits are merged: the Rust clap parity check lands
inside `P5` alongside the Go route and MCP gates; collection curation and query
sharing merge into `P13`; and Tier B destinations, sources, advisor, and
provisioning merge into `P16` so all secret-bearing operator writes share one
commit and secret-input helper.

Sizes: **S** (<300 LOC), **M** (300–1,000 LOC), **L** (>1,000 LOC).

```text
Landing order: P1 (landed) → P2 → P4 → P3 → P5 … P18

  P1 (landed e61994e8: CLI alerts/silences + alert previews) ───┐
  P2 (S1 + S2: delegated checks + action allowlist) ──┬──┬──┬──►│
  P4 (S5: Tier C session-only + Origin + SA guard) ───┼──┼──┼──►│
                                                      │  │  │   ▼
                                                      │  │  └─► P3 (in flight: OAuth step-up CLI+MCP) [needs P2, P4]
                                                      │  │      │
                                                      │  │      │    P5 (Parity manifest + Go/MCP/Rust CI gates) [needs P1, P2, P4]
                                                      │  │      │     │
                                                      │  │      │     ▼
                                                      │  │      │    P6 (CLI output v2 + exit codes) [needs P5]
                                                      │  │      │     ├──► P7 (Read parity: CLI + MCP) [needs P5, P6]
                                                      │  │      │     ├──► P16 (Operator CLI: sources/dest/advisor) [needs P6, P9]
                                                      │  │      │     └──► P17 (Operator CLI: teams/access/admin)   [needs P4, P6, P9]
                                                      │  ▼      │
                                                      │ P8 (S3: Write-time outbound policy) [needs P2]
                                                      ▼  │      │
                                                     P9 (Core + HTTP idempotency keys) [needs P2]
                                                         │      │
                                                         ▼      ▼
                                                     P10 (Saved queries & views writes) [needs P3, P6, P8, P9]
                                                         │
                                                         ▼
                                                     P11 (S6: MCP write plumbing + idempotency + first write tools) [needs P3, P8, P9, P10]
                                                         │
                                                         ▼
                                                     P12 (S4: Per-action approvals + deletes/resolve/outbound) [needs P8, P11]
                                                         │
                                             ┌───────────┼───────────┐
                                             ▼           ▼           ▼
                                        P13 (Coll+   P14 (Dash)  P15 (Reports)
                                        Shares)      [P12]       [P8, P9, P12]
                                        [P7, P12]        │           │
                                             └───────────┴─────┬─────┘
                                                               ▼
                                                   P18 (Close backlog + docs) [needs P13..P17]
```

**Parallel lanes (acyclic; every phase depends only on earlier phases in the landing order):**
- Lane 1 (landed + security foundation): `P1` is landed (`e61994e8`); `P2` and
  `P4` have zero unmet dependencies and can land in parallel; `P3` waits on
  both `P2` and `P4`; `P8` and `P9` wait only on `P2`.
- Lane 2 (parity gate + CLI ergonomics + reads): `P5` waits on `P1`, `P2`, `P4`;
  `P6` waits on `P5`; `P7` waits on `P5`, `P6`.
- Lane 3 (Tier B operator CLI — independent of MCP/approvals): `P16` waits on
  `P6`, `P9`; `P17` waits on `P4`, `P6`, `P9`.
- Lane 4 (Tier A writes, MCP writes, approvals): `P10` -> `P11` -> `P12`, after
  which `P13`, `P14`, and `P15` are mutually independent; `P18` closes once
  `P13`–`P17` merge.

### File ownership by phase

Listed in landing order (`P1 → P2 → P4 → P3 → P5 … P18`):

| Phase | Files it may touch | Size |
|---|---|---|
| `P1` | *(Landed `e61994e8`)* `internal/server/{server,alert_handlers,meta_handlers,audit_routes_test}.go`, `internal/core/{alerts,meta}.go`, `cli/crates/logchef-core/src/api/{alerts,mod,models}.rs`, `cli/crates/logchef-cli/src/commands/{alerts/*,silences.rs}`, `.agents/skills/**`, `cli/crates/logchef-cli/skill*/**` | M |
| `P2` | `internal/core/{alerts,dashboards,saved_queries,silences,collections,destinations,reports}.go`, `internal/server/{alert,dashboard,saved_query,silence,collection,destination,report}_handlers.go`, `internal/server/middleware.go`, `internal/oauth/actions.go`, `internal/server/oauth_actions_test.go`, `internal/core/role_lint_test.go` | M |
| `P4` | `internal/server/{server,middleware,password_handlers,team_handlers,user_handlers,admin_settings_handlers}.go`, `internal/core/teams.go`, `pkg/models/auth.go`, `frontend/src/components/tokens/TokenScopePicker.vue`, `internal/server/security_hygiene_test.go` | S |
| `P3` | `internal/oauth/{scopes,storage,consent,resource,boundary,metadata,clients,audit}.go`, `internal/store/{sqlite,postgres}/{migrations/*,queries.sql,sqlc/*}`, `pkg/models/oauth.go`, `internal/core/alerts.go`, `internal/server/{oauth_handlers,alert_handlers,audit,middleware}.go`, `frontend/src/views/oauth/OAuthConsent.vue`, `frontend/src/views/settings/ConnectedApps.vue`, `frontend/src/views/admin/{AdminSettings,AuditLog}.vue`, `cli/crates/logchef-cli/src/commands/auth.rs`, `cli/crates/logchef-core/src/auth/**`, `.agents/skills/**` | L |
| `P5` | `internal/parity/{manifest.json,planned.txt}`, `internal/server/parity_test.go`, `internal/mcp/parity_test.go`, `cli/crates/logchef-cli/src/cli.rs`, `Justfile` | M |
| `P6` | `cli/crates/logchef-core/src/{error,cache,api/mod}.rs`, `cli/crates/logchef-cli/src/{cli,main,ui,commands/collections}.rs`, `.agents/skills/**`, `cli/crates/logchef-cli/skill*/**` | M |
| `P7` | `cli/crates/logchef-core/src/api/**`, `cli/crates/logchef-cli/src/commands/{collections,dashboards,fields,saved_queries,sources,views,mod}.rs`, `cli/crates/logchef-cli/src/cli.rs`, `internal/mcp/{alerting,investigate,sources,logs,profile,server}.go`, `internal/parity/{manifest.json,planned.txt}`, `.agents/skills/**` | M |
| `P8` | `pkg/models/reports.go`, `internal/core/{outbound,alerts,saved_queries,dashboards,reports,report_runs}.go`, `internal/audit/actions.go` | M |
| `P9` | `internal/store/{sqlite,postgres}/{migrations/*,queries.sql,sqlc/*}`, `internal/core/idempotency.go`, `internal/server/{idempotency.go,server.go,meta_handlers.go}`, `cli/crates/logchef-core/src/api/{mod,reports}.rs`, `cli/crates/logchef-cli/src/commands/reports.rs`, `.agents/skills/**` | M |
| `P10` | `internal/server/{server,saved_query_handlers,saved_view_handlers,audit_routes_test}.go`, `internal/core/{saved_queries,saved_views}.go`, `internal/oauth/actions.go`, `cli/crates/logchef-core/src/api/mod.rs`, `cli/crates/logchef-cli/src/commands/{saved_queries,views}.rs`, `internal/parity/{manifest.json,planned.txt}`, `.agents/skills/**` | M |
| `P11` | `internal/mcp/{server,auth_challenge,audit_write,idempotency,writes_alerts,writes_queries,writes_views}.go`, `internal/server/{mcp_handlers,audit_routes_test}.go`, `rfcs/0009-audit-log.md`, `internal/parity/{manifest.json,planned.txt}` | L |
| `P12` | `internal/store/{sqlite,postgres}/{migrations/*,queries.sql,sqlc/*}`, `pkg/models/approvals.go`, `internal/core/approvals.go`, `internal/oauth/actions.go`, `internal/audit/actions.go`, `internal/server/{server,approval_handlers,alert_handlers,saved_query_handlers,saved_view_handlers,audit_routes_test}.go`, `internal/mcp/{writes_alerts,writes_queries,writes_views}.go`, `frontend/src/views/oauth/ApprovalRequest.vue`, `frontend/src/views/settings/ConnectedApps.vue`, `frontend/src/router/**`, `cli/crates/logchef-cli/src/commands/{alerts/*,saved_queries.rs,views.rs}`, `internal/parity/{manifest.json,planned.txt}`, `.agents/skills/**` | L |
| `P13` | `internal/server/{server,collection_handlers,query_share_handlers,audit_routes_test}.go`, `internal/core/{collections,query_shares}.go`, `internal/oauth/actions.go`, `internal/mcp/writes_collections.go`, `cli/crates/logchef-core/src/api/collections.rs`, `cli/crates/logchef-cli/src/commands/{collections,shares}.rs`, `internal/parity/{manifest.json,planned.txt}`, `.agents/skills/**` | M |
| `P14` | `internal/server/{server,dashboard_handlers,audit_routes_test}.go`, `internal/core/dashboards.go`, `internal/oauth/actions.go`, `internal/mcp/dashboards.go`, `cli/crates/logchef-core/src/api/dashboards.rs`, `cli/crates/logchef-cli/src/commands/dashboards.rs`, `internal/parity/{manifest.json,planned.txt}`, `.agents/skills/**` | M |
| `P15` | `internal/oauth/{scopes,actions}.go`, `internal/server/{server,report_handlers,audit_routes_test}.go`, `internal/core/{reports,report_runs}.go`, `internal/mcp/reports.go`, `cli/crates/logchef-core/src/api/reports.rs`, `cli/crates/logchef-cli/src/commands/reports.rs`, `internal/parity/{manifest.json,planned.txt}`, `.agents/skills/**` | L |
| `P16` | `internal/server/{server,source_handlers,audit_routes_test}.go`, `cli/crates/logchef-core/src/api/{alerts,sources}.rs`, `cli/crates/logchef-cli/src/commands/{destinations,sources,advisor,provisioning,secret_input}.rs`, `internal/parity/{manifest.json,planned.txt}` | M |
| `P17` | `cli/crates/logchef-core/src/api/admin.rs`, `cli/crates/logchef-cli/src/commands/{teams,users,tokens,service_accounts,settings,activity,audit,saved_queries,collections}.rs`, `internal/parity/{manifest.json,planned.txt}` | L |
| `P18` | `internal/parity/{manifest.json,planned.txt}` (delete `planned.txt`), `internal/server/parity_test.go`, `Justfile`, `docs/src/content/docs/integration/agent-parity.mdx`, `.agents/skills/**` | S |

---

### P1. Landed (`e61994e8`): CLI alert and silence writes + alert preview routes

- [x] **Depends on:** none.
- [x] **Files edited:** `internal/server/{server,alert_handlers,meta_handlers,audit_routes_test}.go`, `internal/core/{alerts,meta}.go`, `cli/crates/logchef-core/src/api/{alerts,mod,models}.rs`, `cli/crates/logchef-cli/src/commands/{alerts/*,silences.rs}`, `.agents/skills/logchef/**`, `.agents/skills/logchef-setup/**`, `cli/crates/logchef-cli/skill*/**`, `docs/src/content/docs/integration/cli.mdx`.
- [x] **The one change it built:** Landed on `develop` in commit `e61994e8`. Added dedicated preview routes `POST /api/v1/alerts/preview` and `PUT /api/v1/alerts/:alertID/preview` (same auth/scope/ownership/validation path, zero DB writes, zero audit events, returning `{dry_run, alert, group_by_changed}`), exposed `capabilities.alert_dry_run` in `GET /api/v1/meta`, and added CLI `alerts get|history|instances|create|update|delete|pause|resume|resolve` (with `--dry-run` on create/update) and `silences create|update|delete` authenticated via API token.
- [x] **The result you see:** An operator or CI agent with an `alerts:write` API token can preview and manage alert rules and silences entirely from the terminal; default v1 JSON output (`{"action", "id", "saved", "alert"|"silence"}`) is shipped and preserved by `P6`.
- [x] **Verification:**
  - *Unit:* `just check` and `just check-cli` passed on `e61994e8`, including Go tests in `internal/server/alert_dry_run_test.go` verifying zero writes and zero `audit_events` on preview routes, and Rust HTTP tests in `cli/crates/logchef-cli/tests/alerts.rs`.
  - *Live:* Verified against local dev server in `cli/crates/logchef-cli/tests/alerts_live.rs` (`--dry-run` preview writes zero rules/events, then live create/update/delete).

### P2. Delegated write authority and grant action allowlist (S1 + S2)

- [ ] **Depends on:** none.
- [ ] **Files it edits:** `internal/core/{alerts,dashboards,saved_queries,silences,collections,destinations,reports}.go`, `internal/server/{alert,dashboard,saved_query,silence,collection,destination,report}_handlers.go`, `internal/server/middleware.go`, `internal/oauth/actions.go`, `internal/server/oauth_actions_test.go`, `internal/core/role_lint_test.go`.
- [ ] **The one change it builds:** Implements S1 (all seven `.Role` sites take `access.Principal` and check `p.RequireGlobalAdmin() == nil`, enforced by an AST lint test whose allowlist includes `internal/core/dashboards.go` `DashboardViewer`) and S2 (checked-in action disposition table in `internal/oauth/actions.go` + Fiber middleware gating every `AuthOAuth` mutating route before handler execution, short-circuiting before DB work for sessions and API tokens).
- [ ] **The result you see:** No behavior changes for sessions or API tokens; OAuth principals can no longer inherit a global admin's bypass on edits or destination reads, and every mutating route fails closed for OAuth unless explicitly allowlisted.
- [ ] **Verification:**
  - *Unit:* `go test ./internal/core ./internal/server ./internal/oauth` — AST lint test passes with zero disallowed `.Role` checks (`DashboardViewer` allowlisted); global-admin OAuth principal gets `403` attempting to edit/delete/resolve another user's alert, dashboard, saved query, silence, collection item, destination, or report while the admin's session gets `200`; `GET /notification-destinations` under an admin's OAuth token returns only usable destinations; full Fiber route walk asserts the S2 action allowlist refuses every unlisted mutating route for OAuth (`403`) and short-circuits on session/API-token requests. (Live verification runs in `P3` once OAuth write grants exist.)

### P4. Human-only server policy (S5)

- [ ] **Depends on:** none.
- [ ] **Files it edits:** `internal/server/{server,middleware,password_handlers,team_handlers,user_handlers,admin_settings_handlers}.go`, `internal/core/teams.go`, `pkg/models/auth.go`, `frontend/src/components/tokens/TokenScopePicker.vue`, `internal/server/security_hygiene_test.go`.
- [ ] **The one change it builds:** Replaces `requireSessionOrigin` and `requireSameOrigin` with unified `requireBrowserOrigin` (deriving expected origin from `browser_url` / `public_url` whether OAuth is on or off, and comparing `Origin` with the request `Host` when neither URL is set and OAuth is off), converts all 14 Tier C token-accepting mutations to `requireSession` + `requireBrowserOrigin` (`401 session_required`), adds `requireBrowserOrigin` to `POST /admin/settings/test-email`, guards `/teams/:teamID/members` mutations against targeting service accounts via API token, and retires `users:write`, `tokens:write`, and `settings:write` from new API tokens. Release notes call out that TOML provisioning stays as is and service-account token rotation becomes a human step after `P4`.
- [ ] **The result you see:** A `*` API token can no longer create/revoke tokens, create/modify/delete users or service accounts, set passwords, or alter system settings; every attempt returns `401` with `error_type: "session_required"` and a UI link hint.
- [ ] **Verification:**
  - *Unit:* `just check` and `bun run typecheck && bun run test` — security test sends a `*` API token to all 14 converted routes, `test-email`, and `POST /teams/:id/members` with a service account ID, asserting `401 session_required` / `403`; verifies `requireBrowserOrigin` passes with matching `Origin` and rejects mismatched `Origin` with OAuth on, OAuth off with `public_url` set, and OAuth off with `public_url` unset (comparing `Origin` against request `Host`).
  - *Live:* Using a dev `*` PAT (`just dev-seed`), `curl -H "Authorization: Bearer $PAT" -X POST http://localhost:8125/api/v1/me/tokens` returns HTTP `401` with `"error_type": "session_required"`; creating a token in the web UI at `/settings/profile` still succeeds.

### P3. In flight: OAuth step-up writes for CLI and MCP clients

- [ ] **Depends on:** `P2`, `P4`.
- [ ] **Files it edits:** `internal/oauth/{scopes,storage,consent,resource,boundary,metadata,clients,audit}.go`, `internal/store/{sqlite,postgres}/{migrations/*,queries.sql,sqlc/*}`, `pkg/models/oauth.go`, `internal/core/alerts.go`, `internal/server/{oauth_handlers,alert_handlers,audit,middleware}.go`, `frontend/src/views/oauth/OAuthConsent.vue`, `frontend/src/views/settings/ConnectedApps.vue`, `frontend/src/views/admin/{AdminSettings,AuditLog}.vue`, `cli/crates/logchef-cli/src/commands/auth.rs`, `cli/crates/logchef-core/src/auth/**`, `.agents/skills/**`, `cli/crates/logchef-cli/skill*/**`.
- [ ] **The one change it builds:** Adds OAuth step-up write grants for both CLI (`/api`) and MCP (`/mcp`) clients: append-only `WriteScopes` (widened `uint64` mask), `write_expires_at` (~24h) checked per request in `AuthenticateAccessToken`, explicit default-off write section on `OAuthConsent.vue` naming client + kind badge + redirect origin, Connected Apps write-only revocation (`DELETE /api/v1/me/connected-apps/:grantID/writes`), fail-closed `oauth.writes_enabled` kill switch and `oauth.allow_dcr_writes` (default `false`) read inside the grant query or a few-second TTL cache (settings read error strips writes), `"via <client> sign-in"` audit labels, CLI `logchef auth --allow-writes alerts`, and a **write-time outbound guard** on alert rules (`alert.create`, `alert.update` direct for inside-only rules; attaching an outside destination such as a global webhook or editing a webhook-attached rule returns `403`; silences and deletes denied).
- [ ] **The result you see:** A user runs `logchef auth --allow-writes alerts`, sees an explicit unchecked write section in the browser naming the client and 24h expiry, ticks it, creates an internal alert rule via OAuth, sees `"via Logchef CLI sign-in"` in the Audit Log, is blocked with `403` when attaching a global webhook or editing a webhook-attached rule, and can revoke write access in Connected Apps or toggle `oauth.writes_enabled = false` to stop all OAuth writes across replicas.
- [ ] **Verification:**
  - *Unit:* `just check`, `bun run typecheck && bun run test`, `just check-cli` — SQLite + Postgres tests for partial consent (unchecked write boxes -> read-only grant), per-request expiry 1s past `write_expires_at` with valid access token, fail-closed `oauth.writes_enabled` kill switch (including settings read error stripping writes) and `oauth.allow_dcr_writes = false` blocking DCR writes, write-time outbound guard (grant holder attaches a global webhook -> `403`; grant holder edits a webhook-attached rule -> `403`), and audit event label check.
  - *Live:*
    1. Mint an OAuth token for the dev global admin (`logchef auth`) -> `GET /api/v1/notification-destinations` returns only destinations the admin's own teams/private scope grant (matching MCP `list_destinations`) and `PUT /api/v1/alerts/<other_user_rule>` returns `403` (moved from `P2`).
    2. Run `logchef auth --allow-writes alerts`, approve with box unchecked -> `logchef alerts create` fails with `403`; re-auth and check `alerts` box -> `logchef alerts create` (internal email destination) succeeds with exit `0` and audit event shows `"via Logchef CLI sign-in"`.
    3. Under that grant, attempt to attach a global webhook to a rule -> `403`; attempt to edit a webhook-attached rule -> `403`.
    4. Click "Revoke write access" in `/settings/connected-apps` -> next `alerts create` immediately returns `403` while `logchef alerts list` still returns `200`.
  - *Perf:* `AuthenticateAccessToken` reads `oauth.writes_enabled` (and `oauth.allow_dcr_writes` for DCR grants) inside the existing grant query or a few-second TTL cache, adding no extra per-request DB round-trip in steady state while remaining replica-safe on Postgres.

### P5. Parity manifest and CI gates (Go routes + MCP + Rust clap & skills)

- [ ] **Depends on:** `P1`, `P2`, `P4`.
- [ ] **Files it edits:** `internal/parity/manifest.json`, `internal/parity/planned.txt`, `internal/server/parity_test.go`, `internal/mcp/parity_test.go`, `cli/crates/logchef-cli/src/cli.rs`, `Justfile`.
- [ ] **The one change it builds:** Checks in the complete route manifest (all 176 baseline routes + `P1`'s 2 alert preview routes, using closed-enum `exempt` and `mcp_exempt` reasons and omitting MCP fields on Tier B routes including `POST /reports/:reportID/preview`) and frozen `planned.txt`, and wires all three parity tests into `just check` and `just check-cli`: Fiber route walker (normalized, auto-`HEAD` stripped, closed-enum exemption checks, S2/S5/preview-shadow checks), MCP tool/scope parity test (plus Ask Chef zero-write check), and Rust clap + Tier A skill-reference unit test inside `cli.rs` (Tier B operator commands excluded from skill-sync).
- [ ] **The result you see:** Adding a route without a manifest entry, using a free-text exemption reason, adding an unlisted `planned` route, registering an unmapped MCP tool, or shipping a Tier A CLI command missing from `.agents/skills/logchef/SKILL.md` immediately fails CI with an actionable message printing the missing entry.
- [ ] **Verification:**
  - *Unit:* `just check` and `just check-cli` pass green; mutation tests inside `parity_test.go` verify that stripping one manifest line, adding an unlisted route, adding an undeclared `planned` route, using an invalid `exempt` string, putting an MCP field on a Tier B route, removing `requireSession` from a Tier C route, or registering a colliding `POST /alerts/:id` next to `POST /alerts/preview` each causes a failure.
  - *Live:* Run `just check && just check-cli` end-to-end on the branch -> exit 0, confirming all 178 routes (176 + 2 alert previews) are accounted for with zero warnings.

### P6. CLI agent contract (output version 2 and exit codes)

- [ ] **Depends on:** `P5`.
- [ ] **Files it edits:** `cli/crates/logchef-core/src/{error,cache,api/mod}.rs`, `cli/crates/logchef-cli/src/{cli,main,ui,commands/collections}.rs`, `.agents/skills/logchef/**`, `cli/crates/logchef-cli/skill/**`.
- [ ] **The one change it builds:** Adds strictly opt-in global `--output-version 1|2` (`LOGCHEF_OUTPUT_VERSION`, default `1`), deterministic exit codes `0`–`8`, structured stdout error JSON, paged list envelope (`{items, next_cursor}`), and uniform write envelope (`{action, dry_run, data, changes}`) under **v2 only** — explicitly preserving `P1`'s shipped alert/silence write output (`{"action", "id", "saved", "alert"|"silence"}`), `P9`'s `reports run` output, and `audit list --output json` under default v1. Also adds `--id` / `--name` disambiguation flags on identifier lookup (exit 5 not found, exit 6 ambiguous with candidates) and a stderr deprecation notice on legacy `logchef collections` pointing to `saved-queries`.
- [ ] **The result you see:** Scripts on default v1 see zero output changes (`audit list --output json` stays a bare array; `P1` alert/silence write output and `P9` `reports run` output do not break); agents passing `--output-version 2 --output json` get uniform write envelopes, parseable errors on stdout, stable exit codes, and unambiguous IDs.
- [ ] **Verification:**
  - *Unit:* `just check-cli` — unit tests verify v1 backward compatibility (bare array on `audit list --output json`, `P1` alert/silence write JSON unchanged under v1, exit 1 on errors), v2 uniform write envelope, v2 exit codes `3/4/5/6/7/8` across HTTP 401/403/404/409/400/503 and ambiguous name lookups, and zero stderr contamination on stdout.
  - *Live:* Run `logchef --output-version 2 alerts list --output json` with an invalid token -> exit code `3`, stdout parses via `jq -e '.error.status == 401 and .error.hint != null'`; run `logchef audit list --output json` (v1) -> stdout is still a bare JSON array (`jq -e 'type == "array"'`).

### P7. Read parity (CLI and MCP)

- [ ] **Depends on:** `P5`, `P6`.
- [ ] **Files it edits:** `cli/crates/logchef-core/src/api/**`, `cli/crates/logchef-cli/src/commands/{collections,dashboards,fields,saved_queries,sources,views,mod}.rs`, `cli/crates/logchef-cli/src/cli.rs`, `internal/mcp/{alerting,investigate,sources,logs,profile,server}.go`, `internal/parity/{manifest.json,planned.txt}`, `.agents/skills/logchef/**`, `cli/crates/logchef-cli/skill/**`.
- [ ] **The one change it builds:** Closes the remaining 16 Tier A/B read and cancel gaps across CLI and MCP (`alerts get|history|instances` already landed in `P1`): CLI `context`, `fields --all`, `dashboards get`, `views get`, `saved-queries get`, `sources show|stats|activity|stream-fields`, `cancel <query-id>`, `meta`, and real `collections list|get|items|members|teams` (preserving legacy `collections <saved-query>` fallback behind a flag/notice); MCP `get_alert`, `list_alert_instances`, `list_query_history`, `get_collection`, `list_collection_items`, `get_saved_view`, `get_source`, `get_source_stats`, `get_source_activity`, `get_stream_fields`, plus full fields on `get_meta` and `get_profile`.
- [ ] **The result you see:** Agents on either CLI or MCP can inspect every single investigation object (alerts, instances, history, saved queries, saved views, collections, dashboards, source health/stats/activity/stream fields) without falling back to the UI, and `planned.txt` drops by 16 lines.
- [ ] **Verification:**
  - *Unit:* `just check` and `just check-cli` — HTTP request-line tests for each new CLI command, MCP unit tests for each new read tool (including `ReadOnlyHint: true` and scope filtering), and parity tests pass.
  - *Live:* Against dev server: `logchef collections list --output json` returns the auto-created personal collection; `logchef sources stats <id> --output json` returns source stats; MCP `tools/call` for `get_alert`, `list_alert_instances`, and `get_source_stats` returns structured JSON matching the HTTP responses.

### P8. Landed (`24e9c03f` to `0563f41a`): Write-time outbound policy (S3)

- [x] **Depends on:** `P2`.
- [x] **Files edited:** `internal/core/{outbound,alerts,saved_queries,dashboards,reports,report_recipients,report_runs}.go`, `internal/alerts/manager.go`, the HTTP handlers in `internal/server/`, both SQL stores and their generated bindings, `internal/reports/run.go`, and `pkg/models/reports.go`.
- [x] **The one change it built:** `core.OutboundExposure` lists outside alert destinations and groups external email addresses by report ID. A saved query or dashboard includes every dependent report, even when paused. OAuth writes check both the current and proposed recipients. Until `P12` provides approvals, an outbound write fails with `403 outbound_approval_required`. The grant action table and live scopes stay unchanged.
- [x] **The result you see:** Alerts keep paging. When external email policy prevents a report from reaching anyone, its run records `skipped` with reason `outbound_policy`. The owner gets a notice after the run commits. Eligible internal recipients still receive their copies.
- [x] **Concurrent writes.** The lock order in `internal/core/outbound.go`
  keeps report sources and alert destinations stable through the write.
  An OAuth manual run carries its delivery policy in memory. Any outside
  address added after the claim gets a skipped delivery with reason
  `outbound_policy`. If the process stops before execution, no other worker
  resumes the run. Cleanup marks it `interrupted` with reason `process_stopped`
  after the deadline and grace period.
- [x] **Verification:** `just check` passed with SQLite and Postgres. `TestOutboundExposure`, `TestOutboundWrites`, and `TestOutboundReportDelivery` cover S3 on both stores. The handler tests inject the authenticated principal so the scope and action gates cannot mask an outbound check. `ListDependentReportEmails` reads all email rows in one query through `idx_reports_saved_query` or `idx_reports_dashboard` and `idx_report_recipients_target`.

### P9. Core and HTTP idempotency keys

- [x] **Server landed.** P2 supplies the action IDs. SQLite migration 63
  and Postgres migration 37 add `idempotency_keys`. The HTTP middleware
  calls `core.DoIdempotent` after the route's access checks. The same helper
  is available to P11. `GET /api/v1/meta` advertises
  `capabilities.idempotency_keys`.
  - A session uses its user ID. API tokens and OAuth grants also include
    their token or grant ID. The hash covers the target and JSON input,
    including path IDs, query options and dashboard schema headers.
  - A reservation has a two-minute lease. An expired reservation can be
    replaced atomically. Only the current reservation ID can commit a
    create or start a send. The create or report claim transaction marks
    the reservation as sealed. A keyed manual run takes its cooldown in
    that same transaction. A direct send seals the key before delivery.
  - Validation failures, rollbacks and panics release unsealed keys.
    After sealing, a disconnect does not cancel a test send or the reads
    needed to build a response. A confirmed SMTP rejection replays its
    status without provider details. If the response cannot be built or
    the SMTP acknowledgement is lost, the caller gets
    `409 idempotency_outcome_unknown`. The key stays sealed. Retries get
    the same error once the lease ends. Check the object or delivery
    before using another key.
    Completed and sealed keys expire after 24 hours. Background cleanup
    removes expired rows.
  - Token and query share creates return their secret only once. A retry
    gets `409 idempotency_response_unavailable`. Source and destination
    creates replay the ID. Destination tests replay the overall `ok` flag.
    Manual alert resolution also accepts keys because it queues notifications.
    Streaming log downloads, previews and reads create no object.
- [ ] **CLI remains open.** Add `--idempotency-key` and automatic keys on
  creates and sends, update the bundled skills, and add `--output json` on
  `reports run`. Preserve v1 compatibility and keep P6's v2 envelope opt-in.
- [ ] **The result you see:** Retrying a timed-out `reports run` or `alerts create` with the same `--idempotency-key` never creates duplicate objects or sends duplicate emails, concurrent duplicate retries get `409 idempotency_in_progress`, and reusing a key with a changed payload returns exit `6` (`409`).
- [ ] **Verification:**
  - *Unit:* `just check` and `just check-cli` — SQLite + Postgres conformance tests for `internal/core/idempotency.go` and HTTP middleware covering pre-execution insert, concurrent duplicate -> `409 idempotency_in_progress`, completed replay (`Idempotency-Replayed: true`), body-mismatch `409 idempotency_conflict`, principal and `ActionID` isolation, TTL pruning, and CLI `--idempotency-key` header emission.
  - *Live:* Run `logchef reports run <id> --idempotency-key k-test-1 --output json` twice -> first response creates run ID `N`, second response returns the exact same run ID `N` and `logchef reports runs <id>` shows only 1 run; rerun with `--all` and same key `k-test-1` -> exits `6` (`409`).
  - *Perf:* `idempotency_keys` lookups use the unique index on `(principal_key, action_id, idempotency_key)` verified by `EXPLAIN QUERY PLAN` on SQLite and Postgres (no full table scan).

### P10. Saved queries and saved views writes (CLI + preview routes)

- [ ] **Depends on:** `P3`, `P6`, `P8`, `P9`.
- [ ] **Files it edits:** `internal/server/{server,saved_query_handlers,saved_view_handlers,audit_routes_test}.go`, `internal/core/{saved_queries,saved_views}.go`, `internal/oauth/actions.go`, `cli/crates/logchef-core/src/api/mod.rs`, `cli/crates/logchef-cli/src/commands/{saved_queries,views}.rs`, `internal/parity/{manifest.json,planned.txt}`, `.agents/skills/**`, `cli/crates/logchef-cli/skill*/**`.
- [ ] **The one change it builds:** Adds preview routes for saved queries (`POST /saved-queries/preview`, `PUT/DELETE /saved-queries/:queryID/preview`) and saved views (`POST .../views/preview`, `PUT/DELETE .../views/:viewID/preview`), enables OAuth step-up grant actions for create/update/set-default/clear-default (subject to S3 for queries feeding external reports), and ships CLI `saved-queries create|update|delete` and `views create|update|delete|set-default|clear-default` (deletes API-token-only until `P12`).
- [ ] **The result you see:** An agent with an OAuth step-up grant for `saved_queries` or `saved_views` can preview, save, update, and default-pin investigation queries and Explorer views from the CLI.
- [ ] **Verification:**
  - *Unit:* `just check` and `just check-cli` — preview zero-write/zero-audit tests, `--if-revision` CAS conflict tests on saved views, S3 refusal when updating a query tied to an external report via OAuth, and CLI HTTP request-line tests.
  - *Live:* Authenticate via `logchef auth --allow-writes saved_queries,saved_views`; run `logchef saved-queries create --dry-run ...` -> exit 0, nothing saved; create without `--dry-run`, verify via `logchef saved-queries get <id> --output json`; create and set default saved view via `logchef views create` + `views set-default`.

### P11. MCP write plumbing, idempotency, and non-destructive write tools (S6)

- [ ] **Depends on:** `P3`, `P8`, `P9`, `P10`.
- [ ] **Files it edits:** `internal/mcp/{server,auth_challenge,audit_write,idempotency,writes_alerts,writes_queries,writes_views}.go`, `internal/server/{mcp_handlers,audit_routes_test}.go`, `rfcs/0009-audit-log.md`, `internal/parity/{manifest.json,planned.txt}`.
- [ ] **The one change it builds:** Implements S6 in full (`AfterListTools` list filtering + `authorizeToolCall` middleware, per-tool `mcp/www_authenticate` challenges, no-challenge kill switch for `oauth.writes_enabled = false`, `oauth.allow_dcr_writes = false` on DCR clients, and Ask Chef, per-request grant expiry check, shared fail-closed transactional MCP audit helper, RFC 0009 update), wires MCP create/send tools through `internal/core/idempotency.go` (`internal/mcp/idempotency.go`) keyed on `(principal, S2 ActionID, idempotency_key)` with pre-execution reservation and `409` / `idempotency_in_progress` on concurrent duplicates, and registers the first 8 non-destructive MCP write tools: `create_alert`, `update_alert`, `create_saved_query`, `update_saved_query`, `create_saved_view`, `update_saved_view`, `set_default_saved_view`, `clear_default_saved_view` (each with `dry_run`, `idempotency_key` on creates, structured output, and explicit non-readOnly annotations).
- [ ] **The result you see:** MCP hosts (Claude Code, Cursor, hosted web apps) can create and edit alerts, saved queries, and saved views over `/mcp` with step-up OAuth consent, idempotent retries, targeted reauth challenges on stale tool calls, and fail-closed transactional audit logs.
- [ ] **Verification:**
  - *Unit:* `just check` — all S6 tests (stale call targeted challenge naming only `alerts:write`, zero challenge when `oauth.writes_enabled = false`, refusal 1s after `write_expires_at`, Ask Chef zero write tools, fail-closed audit rollback on SQLite and Postgres, HTTP vs MCP audit event parity, MCP parity test green) plus MCP idempotency tests (replay on identical `idempotency_key`, `idempotency_conflict` on changed input, and `idempotency_in_progress` on concurrent duplicate calls).
  - *Live:* Connect to local `/mcp` with a read-only OAuth token -> `tools/list` omits `create_alert`, calling `create_alert` returns `isError: true` with `_meta["mcp/www_authenticate"]` naming only `alerts:write`; step up consent for `alerts:write` -> `create_alert` with `dry_run: true` returns preview with zero DB writes, then `dry_run: false` with `idempotency_key: "mcp-k-1"` creates the alert and writes one `alert.create` event with `auth_method = "oauth_mcp"`; repeating `create_alert` with `idempotency_key: "mcp-k-1"` replays the same alert ID without creating a duplicate.
  - *Perf:* `AfterListTools` and `authorizeToolCall` evaluate in-memory scope/action maps with zero per-tool DB lookups.

### P12. Per-action approvals and destructive / outbound writes (S4)

- [ ] **Depends on:** `P8`, `P11`.
- [ ] **Files it edits:** `internal/store/{sqlite,postgres}/{migrations/*,queries.sql,sqlc/*}`, `pkg/models/approvals.go`, `internal/core/approvals.go`, `internal/oauth/actions.go`, `internal/audit/actions.go`, `internal/server/{server,approval_handlers,alert_handlers,saved_query_handlers,saved_view_handlers,audit_routes_test}.go`, `internal/mcp/{writes_alerts,writes_queries,writes_views}.go`, `frontend/src/views/oauth/ApprovalRequest.vue`, `frontend/src/views/settings/ConnectedApps.vue`, `frontend/src/router/**`, `cli/crates/logchef-cli/src/commands/{alerts/*,saved_queries.rs,views.rs}`, `internal/parity/{manifest.json,planned.txt}`, `.agents/skills/**`, `cli/crates/logchef-cli/skill*/**`.
- [ ] **The one change it builds:** Implements S4 (`agent_approvals` table, session-only + Origin-checked approval routes, direct `/approvals/:id` page plus an in-app **Pending approvals** list in `/settings/connected-apps` with CLI/MCP hints pointing to the in-app list, atomic single-use consumption bound to grant/action/target/revision/body SHA-256, 10-minute expiry, and a cap of 10 pending approvals per grant returning `429` without minting a new row), adds alert delete/resolve preview routes (`DELETE /alerts/:id/preview`, `POST /alerts/:id/resolve/preview`), updates `internal/oauth/actions.go` to enable S4-gated actions, adds CLI `--approval` on `alerts delete|resolve|update` (CLI `alerts resolve` itself already landed in `P1`) and saved queries/views, and adds MCP `delete_alert`, `resolve_alert` (single `group_key` required), `delete_saved_query`, `delete_saved_view` plus approved outbound edits.
- [ ] **The result you see:** An agent holding a step-up grant can delete rules/queries/views, resolve one firing alert group, or update an outbound rule — each time receiving an approval ID, direct `/approvals/:id` link, and hint pointing to the in-app pending list in Connected Apps so the operator can confirm before the write commits.
- [ ] **Verification:**
  - *Unit:* `just check`, `bun run typecheck && bun run test`, `just check-cli` — full S4 test suite (403 without approval, 200 with valid approval, replay rejected, body-tamper rejected, concurrent target-edit rejected, expired rejected, 11th pending approval on one grant returns `429` without minting a new row, resolve-all rejected for grants, bearer token on `/approvals/:id/decision` gets 401 `session_required`).
  - *Live:* Under an OAuth step-up grant, run `logchef alerts delete <id> --output-version 2 --output json` -> exits `4` with `approval_id`, `approval_url`, and hint pointing to Connected Apps; open Connected Apps pending list (or `approval_url`) in browser session, verify diff shown, click Approve; rerun `logchef alerts delete <id> --approval <id>` -> exits `0` and deletes rule; rerun same command -> exits `4` (single-use). Repeat via MCP `resolve_alert` with a specific `group_key`.

### P13. Collections curation and query sharing (CLI + MCP)

- [ ] **Depends on:** `P7`, `P12`.
- [ ] **Files it edits:** `internal/server/{server,collection_handlers,query_share_handlers,audit_routes_test}.go`, `internal/core/{collections,query_shares}.go`, `internal/oauth/actions.go`, `internal/mcp/writes_collections.go`, `cli/crates/logchef-core/src/api/collections.rs`, `cli/crates/logchef-cli/src/commands/{collections,shares}.rs`, `internal/parity/{manifest.json,planned.txt}`, `.agents/skills/**`, `cli/crates/logchef-cli/skill*/**`.
- [ ] **The one change it builds:** Adds CLI and MCP tools (no preview routes; outside the six preview-backed families) for collections curation (`create_collection`, `update_collection`, `delete_collection` via S4, `add_collection_item` pin-only direct / `managed` via S4, `remove_collection_item`, `convert_collection_item` via S4) and query shares (`create_query_share`, `get_query_share`, `delete_query_share`), plus Tier B API-token-only CLI commands for collection members and team shares (`collections members add|update|remove`, `collections teams add|remove`).
- [ ] **The result you see:** Agents can organize saved queries into collections and share query links from both CLI and MCP, while delegating edit rights (`managed` links) requires S4 approval and sharing collections with users/teams stays API-token-only.
- [ ] **Verification:**
  - *Unit:* `just check` and `just check-cli` — tests verifying pin add works under `collections:write` grant, `managed` add/convert requires S4 approval (or token/session), `collections members/teams` rejects OAuth grants (S2), and query share create/get/delete work in CLI and MCP.
  - *Live:* Under OAuth `collections:write` + `query_shares:write`, create a collection, pin a query via MCP `add_collection_item`, attempt pin->managed conversion -> receives `approval_required` naming the collection editors; create and open a query share link via `logchef shares create` and `logchef shares get <token>`.

### P14. Dashboards writes (CLI + MCP)

- [ ] **Depends on:** `P12`.
- [ ] **Files it edits:** `internal/server/{server,dashboard_handlers,audit_routes_test}.go`, `internal/core/dashboards.go`, `internal/oauth/actions.go`, `internal/mcp/dashboards.go`, `cli/crates/logchef-core/src/api/dashboards.rs`, `cli/crates/logchef-cli/src/commands/dashboards.rs`, `internal/parity/{manifest.json,planned.txt}`, `.agents/skills/**`, `cli/crates/logchef-cli/skill*/**`.
- [ ] **The one change it builds:** Adds dashboard preview routes (`POST /dashboards/preview`, `PUT/DELETE /dashboards/:dashboardID/preview` — delete preview includes cascade report count), enables `dashboards:write` grant actions, and ships CLI `dashboards create|update|delete|export` (whole-document JSON with `--file` / stdin and `--if-revision`) plus MCP `create_dashboard`, `update_dashboard`, and S4-gated `delete_dashboard`.
- [ ] **The result you see:** An agent can export a dashboard JSON, add or edit panels with dry-run validation and CAS revision checking, and delete a dashboard through an approval displaying how many scheduled reports will be removed with it.
- [ ] **Verification:**
  - *Unit:* `just check` and `just check-cli` — tests for CAS revision mismatch (409 -> exit 6), S1 (admin OAuth cannot edit/delete another user's dashboard), S3 (editing dashboard feeding an external report requires approval), delete preview cascade count, and MCP structured output schemas.
  - *Live:* `logchef dashboards create --file dash.json --dry-run` -> exit 0, nothing stored; create dashboard, add a panel via `dashboards update <id> --file dash2.json --if-revision 1` -> revision increments to 2; trigger `delete_dashboard` via MCP on a dashboard with 1 scheduled report -> returns `approval_required` stating `"also removes 1 report"`.

### P15. Scheduled reports parity (CLI + MCP)

- [ ] **Depends on:** `P8`, `P9`, `P12`.
- [ ] **Files it edits:** `internal/oauth/{scopes,actions}.go`, `internal/server/{server,report_handlers,audit_routes_test}.go`, `internal/core/{reports,report_runs}.go`, `internal/mcp/reports.go`, `cli/crates/logchef-core/src/api/reports.rs`, `cli/crates/logchef-cli/src/commands/reports.rs`, `internal/parity/{manifest.json,planned.txt}`, `.agents/skills/**`, `cli/crates/logchef-cli/skill*/**`.
- [ ] **The one change it builds:** Appends `reports:read` to `oauth.ReadScopes`, adds write dry-run preview routes (`POST /reports/preview`, `PUT/DELETE /reports/:reportID/preview`, `POST /reports/:reportID/run/preview` — cleanly distinct from RFC 0008's existing `POST /reports/:reportID/preview` email render route, which is Tier B with no MCP field), keeps `report.create` and `report.delete` CLI-and-UI-only (Tier B, never grant-approvable), records the triggering grant/client on agent-triggered report runs (via a `report.run` audit event or run-history attribution field), ships full CLI coverage (`reports get|create|update|delete|pause|resume|claim|preview-email|leave|recipient-options`), and adds MCP read tools (`list_reports`, `get_report`, `list_report_runs`, `list_report_recipient_options`) plus inside-only lifecycle tools (`pause_report`, `resume_report`, `run_report`, `update_report`) with S3/S4 gating for external recipients and `report.claim`.
- [ ] **The result you see:** Agents can inspect reports and manage inside-only report runs/pauses from CLI or MCP (with every agent-triggered run attributed to its grant/client), operators can create/delete/claim/manage all reports from the CLI, and any outside-recipient delivery or ownership claim goes through S4 approval (or API token).
- [ ] **Verification:**
  - *Unit:* `just check` and `just check-cli` — tests verifying `POST /reports/preview` does not collide with `POST /reports/:reportID/preview`, `POST /reports/:reportID/preview` has no MCP field in the manifest, OAuth `reports:read` stays bit-compatible with existing tokens, `report.create` and `report.delete` return `403` for OAuth grants even with an approval, `report.claim` and external-recipient edits/runs require S4 approval under OAuth, agent-triggered `reports run` / `run_report` records the triggering grant/client, and `reports run` / `run_report` obeys the shared core idempotency helper.
  - *Live:* Create an inside-only report via CLI (`--dry-run` then live), pause and resume it via MCP `pause_report`/`resume_report`, run it via `run_report` with an `idempotency_key` and verify the grant/client is recorded on the run/audit event; attempt `reports claim <orphaned-id>` under OAuth -> returns `403 approval_required`.

### P16. Operator CLI: sources, destinations, schema advisor, and provisioning

- [ ] **Depends on:** `P6`, `P9`.
- [ ] **Files it edits:** `internal/server/{server,source_handlers,audit_routes_test}.go`, `cli/crates/logchef-core/src/api/{alerts,sources}.rs`, `cli/crates/logchef-cli/src/commands/{destinations,sources,advisor,provisioning,secret_input}.rs`, `internal/parity/{manifest.json,planned.txt}`.
- [ ] **The one change it builds:** Adds shared secret-input handling (`--secret-file` / `--secret-stdin`, refusing secrets on CLI argv), source preview routes (`POST /admin/sources/preview`, `PUT/DELETE /admin/sources/:sourceID/preview` — no preview routes for destinations or advisor schedule/dismissals), and 15 Tier B API-token-only CLI commands for notification destinations (`destinations create|update|delete|test`), admin sources (`sources list --all`, `sources create|update|delete|validate`, `sources stats|activity --admin`), schema advisor (`advisor schedule|dismiss|restore`), and `provisioning export`. Tier B operator commands are excluded from the agent skill-sync check.
- [ ] **The result you see:** Operators and CI pipelines can provision sources (with `--dry-run`), validate connections, configure notification destinations, manage schema advisor findings, and export provisioning TOML/JSON entirely from the CLI without putting credentials in process arguments or shell history.
- [ ] **Verification:**
  - *Unit:* `just check` and `just check-cli` — tests verifying secret-file/stdin reading (and rejection of bare secret flags), source preview zero-write/zero-audit behavior, `Idempotency-Key` on destination test/create and source create, and OAuth rejection (`403`) on all Tier B routes.
  - *Live:* Using an admin API token, run `logchef sources validate --file vl.json --secret-stdin < /dev/null`, `logchef sources create --dry-run --file vl.json`, `logchef destinations test --id <id> --idempotency-key d-1`, and `logchef provisioning export --output json` -> all exit `0` with valid JSON; repeat with OAuth token -> exits `4`.

### P17. Operator CLI: teams, access, and admin reads

- [ ] **Depends on:** `P4`, `P6`, `P9`.
- [ ] **Files it edits:** `cli/crates/logchef-core/src/api/admin.rs`, `cli/crates/logchef-cli/src/commands/{teams,users,tokens,service_accounts,settings,activity,audit,saved_queries,collections}.rs`, `internal/parity/{manifest.json,planned.txt}`.
- [ ] **The one change it builds:** Closes all remaining 26 Tier B operator and admin-read routes in the CLI (API token only; no preview routes for teams, team members, or source links): `teams create|get|update|delete`, `teams members list|add|update|remove`, `teams sources link|unlink`, `teams memberships`, `users list|get` (covering both `/admin/users` and team-admin `/users`), `tokens list`, `service-accounts list|tokens|teams`, `settings list|get` (including `--category`), `activity` (`GET /admin/query-stats`), `audit export` (NDJSON stream to stdout or `--out`), `saved-queries --all` (`GET /admin/saved-queries`), and `collections links-report` (`GET /admin/collection-links/report`). Tier B operator commands are excluded from the agent skill-sync check.
- [ ] **The result you see:** Every non-human-only administrative read and team/source-link operation is scriptable from the CLI with an API token, while Tier C mutations remain blocked by S5.
- [ ] **Verification:**
  - *Unit:* `just check` and `just check-cli` — HTTP request-line tests for all 26 routes, managed-team 403 (`ManagedResourceError` -> exit `4`) handling, NDJSON streaming test for `audit export`, and S5 test confirming `teams members add` refuses service-account IDs under API token.
  - *Live:* Using an admin API token, create a team, link a source, add a human member, verify via `logchef teams members list <team>`, export audit events via `logchef audit export --out /tmp/audit.ndjson` (valid NDJSON lines + `audit_event.export` recorded), then unlink and delete the team.

### P18. Close the parity backlog and publish generated matrix

- [ ] **Depends on:** `P13`, `P14`, `P15`, `P16`, `P17`.
- [ ] **Files it edits:** `internal/parity/manifest.json`, delete `internal/parity/planned.txt`, `internal/server/parity_test.go`, `Justfile`, `docs/src/content/docs/integration/agent-parity.mdx`, `.agents/skills/**`, `cli/crates/logchef-cli/skill*/**`.
- [ ] **The one change it builds:** Deletes the now-empty `internal/parity/planned.txt`, tightens `parity_test.go` so `"planned": true` fails CI unconditionally, locks the three remaining non-route classifications (`POST .../logs/windowed` as `variant_of: POST .../logs/query`, `GET/PUT /me/preferences` and `GET /admin/update-status` as `exempt: ui_only`), and adds `just parity-matrix` generating the public capability matrix docs page from `manifest.json`.
- [ ] **The result you see:** CI holds agent parity at 100% permanently with zero planned backlog; every future route PR must ship its CLI command, MCP tool (if Tier A), Tier A skill docs, and manifest entry together.
- [ ] **Verification:**
  - *Unit:* `just check && just check-cli` pass with `planned.txt` deleted; adding a dummy `"planned": true` entry in a test fails `parity_test.go`.
  - *Live:* Run `just parity-matrix && git diff --exit-code docs/` -> exit 0, confirming generated docs match the live route table at 100%.

*Note on sibling RFC 0004 (Log patterns and compare, accepted, not yet built):*
its units LP11 and LP12 already specify the MCP tools and CLI commands for
`POST .../logs/patterns` and `POST .../logs/compare`. Once `P5` lands, CI
automatically requires those routes to carry their CLI/MCP entries when RFC
0004 merges.

## Decisions

All operator decisions are settled and approved:

| # | Decision | Settled resolution |
|---|---|---|
| 1 | **Automation after S5 (`P4`)** | TOML provisioning (`internal/provisioning/`) stays as is for teams, sources, and bootstrap admin. Release notes state explicitly that service-account token rotation becomes a human step in the web UI after `P4`. |
| 2 | **Outbound paging destinations (S3, `P8`)** | Never hold a page. Drop the `held` delivery state and send-time provenance columns entirely. Alerts use write-time refusal only: write-time S4 guarantees a paging rule carries no unapproved agent change. For reports, a send refused by outbound policy records the existing `skipped` run status with a reason and notifies the owner. |
| 3 | **Approval queue location (S4, `P12`)** | Both: a direct `/approvals/:id` link and an in-app **Pending approvals** list in `/settings/connected-apps`. CLI and MCP hints point users to the in-app list. Pending approvals are capped at 10 per grant (further refused requests return `429` without minting a new approval). |
| 4 | **Dynamic-client write switch (`P3`)** | Separate switch named **`oauth.allow_dcr_writes`**, default **`false`**, owned by `P3`. Both `oauth.writes_enabled` and `oauth.allow_dcr_writes` fail closed on settings read errors and are read inside the grant query or a few-second TTL cache for multi-replica Postgres consistency. |
| 5 | **MCP report creation and deletion (`P15`)** | `report.create` and `report.delete` are CLI and UI only, Tier B, and never grant-approvable. MCP gets report reads (`list_reports`, `get_report`, `list_report_runs`, `list_report_recipient_options`) and inside-only lifecycle tools (`pause_report`, `resume_report`, `run_report`, `update_report`). |
| 6 | **MCP writes via OAuth step-up consent** | MCP gains Tier A write tools behind the shared OAuth step-up consent flow (default-off write boxes, ~24h write expiry, Connected Apps write revocation, fail-closed `oauth.writes_enabled` kill switch, `"via <client> sign-in"` audit labels). |
| 7 | **Human-only list as server policy** | Tier C mutations are enforced on the server via `requireSession` + `requireBrowserOrigin` (`401 session_required`), never merely omitted from the CLI or MCP. |
| 8 | **Dedicated preview routes, never `?dry_run`** | Preview changes only through dedicated `/preview` routes (never `?dry_run=true`), scoped to the six families where validation or cascades matter: alerts, saved queries, saved views, dashboards, reports, and sources. |
| 9 | **`P1` landed on `develop`** | Commit `e61994e8` landed CLI alert inspection/writes, silence writes, and preview routes `POST /api/v1/alerts/preview` and `PUT /api/v1/alerts/:alertID/preview` (advertised via `capabilities.alert_dry_run`). `P6`'s v2 output envelope is strictly opt-in so `P1` and `P9` v1 output stays intact. |

## Unverified claims

Everything verified directly against `develop` at `4b4fd542` and `e61994e8`
(all 176 baseline routes + 2 `P1` alert preview routes, all 7 `.Role` bypasses
in `internal/core/`, `mcp-go@v1.1.1` `WithToolFilter` vs `Hooks.AddAfterListTools`,
Fiber v3 `autoHead` pruning, alert webhook/Slack/Alertmanager payloads,
`POST /reports/:reportID/preview`, `P1`'s shipped CLI output in `cli.mdx`, and
frontend views/stores) is stated as fact above. Only these items remain
unverified until implementation:

1. **In-flight slice `P3`:** not yet merged into `develop`, so exact CLI
   `--allow-writes` flag spelling and UI layout details come from the approved
   design rather than checked-in code.
2. **Third-party MCP host reauthorization UX:** `mcp-go@v1.1.1` supports
   returning `_meta["mcp/www_authenticate"]` from `tools/call` (already used in
   `internal/mcp/auth_challenge.go:58`), and the spec defines targeted
   `insufficient_scope` challenges, but how every external MCP host (Claude
   Code, Cursor, ChatGPT, claude.ai) handles a mid-session scope step-up needs
   live testing in `P11`.
3. **Phase size estimates (`S`/`M`/`L`):** rough LOC estimates, not measured
   diffs.

## Appendix A: Capability matrix

Baseline verified directly against `develop` at `4b4fd542` (totals below are the
`4b4fd542` baseline); `P1` subsequently landed at `e61994e8` and is reflected in
the Alerts, Silences, and Alert preview routes tables below.

How to read the matrix:

- **Gate:** token scope (`requireTokenScope` / `requireTeamHasSource`) plus
  role, session, Origin, or feature middleware. `admin` means the `/admin`
  group (`requireAuth` + `requireAdmin`, which refuses OAuth). Sessions hold
  every scope. Alert/silence routes require alerting enabled; report routes
  require reports enabled.
- **CLI** and **MCP:** `yes`, `partial`, `in flight`, `no`, or `n/a` (protocol
  and infrastructure routes).
- **Auth today:** credentials accepted at `4b4fd542`. `OAuth` means all
  required scopes are in `oauth.ReadScopes` (10 scopes) and the route is not
  under `/admin` or `requireSession`.
- **Target tier:** `A` (Agent: CLI + MCP), `B` (Operator: CLI only),
  `C` (Human-only: session + Origin), `D` (Exempt).
- Paths are under `/api/v1` unless prefixed with `/metrics`,
  `/oauth/{authorize,token,revoke}`, `/.well-known`, `/mcp`, or `/*`
  (`/api/v1/oauth/requests/*` is written with its full `/api/v1` prefix to
  distinguish it from the root `/oauth/*` protocol routes). OAuth and MCP
  routes register only when `auth.oauth.enabled` is true.

### Verified totals

| Surface | Total | Yes | Partial | In flight | No | n/a |
|---|---:|---:|---:|---:|---:|---:|
| **CLI** | **176** | **31** | **7** | **6** | **115** | **17** |
| **MCP** | **176** | **23** | **6** | **0** | **130** | **17** |

- **By HTTP method:** `76 GET`, `53 POST`, `20 PUT`, `27 DELETE` (`176` total).
- **By auth at `4b4fd542`:**
  - `48` REST routes reachable via OAuth sign-in (also accept API token or
    session).
  - `102` REST routes requiring API token or browser session (including 14
    Tier C mutations that move to session-only in `P4`).
  - `9` browser-session-only routes (`8` behind `requireSession` plus
    `POST /api/v1/auth/logout`).
  - `17` protocol / public / transport routes (`1` `POST /mcp` taking an OAuth
    MCP-audience token, `1` `GET /api/v1/meta` public, `2` infra, `3` sign-in,
    `7` OAuth protocol/discovery, `2` MCP 405 stubs, `1` `GET /*` SPA fallback).
- **MCP extras without their own route:** 3 tools (`compare_windows`,
  `top_values`, `open_investigation`), 3 resource templates
  (`logchef://team/{team_id}/source/{source_id}/schema`,
  `logchef://source/{source_id}/saved-queries`,
  `logchef://saved-query/{query_id}`), and 2 prompts (`investigate_error_spike`,
  `investigate_alert`).
- **Local / meta CLI commands not mapped 1:1 to a route:** 7 (`auth`, `doctor`,
  `open` call `/meta`, `/me`, `/me/teams`, `/teams/:id/sources`, `/oauth/*`;
  `config`, `agent`, `skills`, `completions` are purely local).
- **API routes with no web UI caller in `frontend/src/api/`:** 5
  (`POST /teams/:teamID/sources/:sourceID/logs/export`,
  `GET /admin/provisioning/export`, `DELETE /query-shares/:token`,
  `GET /admin/settings/category/:category`,
  `GET /teams/:teamID/sources/:sourceID/views/:viewID`).
- **Client-side-only web UI actions:** 16 (listed at the end of Appendix A).

### Infrastructure and browser sign-in (7 routes)

| Action | Route | Gate | CLI | MCP | Auth today | Tier |
|---|---|---|---|---|---|---|
| Prometheus metrics | `GET /metrics` | public | n/a | n/a | public | D |
| Health check | `GET /health` | public | n/a | n/a | public | D |
| Server metadata | `GET /meta` | public | partial (read by `doctor`, `auth`, `open`; no standalone command) | partial (`get_meta` returns version and timeout only) | public | A |
| Start OIDC sign-in | `GET /auth/login` | public, authLimiter | n/a | n/a | public | C |
| Local password sign-in | `POST /auth/local/login` | public, authLimiter | n/a | n/a | public | C |
| OIDC callback | `GET /auth/callback` | public, authLimiter | n/a | n/a | public | C |
| Sign out of browser session | `POST /auth/logout` | no middleware; revokes cookie session | n/a | n/a | session only | C |

### Profile, preferences, and personal API tokens (9 routes)

| Action | Route | Gate | CLI | MCP | Auth today | Tier |
|---|---|---|---|---|---|---|
| Show current user | `GET /me` | `profile:read` | yes (`whoami`, `auth --status`, `doctor`) | partial (`get_profile` returns id, name, email) | OAuth, token, session | A |
| List my teams | `GET /me/teams` | `teams:read` | yes (`teams`) | yes (`get_teams`) | OAuth, token, session | A |
| Read UI preferences | `GET /me/preferences` | `profile:read` | no | no | OAuth, token, session | D (UI-only) |
| Update UI preferences | `PUT /me/preferences` | `profile:write` | no | no | token, session | D (UI-only) |
| Change own password | `PUT /me/password` | `requireSession` + `requireSessionOrigin` | no | no | session only | C |
| List my query history | `GET /me/query-history` | `logs:read` | yes (`history`) | no | OAuth, token, session | A |
| List my API tokens | `GET /me/tokens` | `tokens:read` | no | no | token, session | B |
| Create an API token | `POST /me/tokens` | `tokens:write` | no | no | token, session (C in P4) | C |
| Revoke an API token | `DELETE /me/tokens/:tokenID` | `tokens:write` | no | no | token, session (C in P4) | C |

### Query shares (3 routes)

| Action | Route | Gate | CLI | MCP | Auth today | Tier |
|---|---|---|---|---|---|---|
| Open a share link | `GET /query-shares/:token` | `query_shares:read` | no | no | token, session | A |
| Delete a share link | `DELETE /query-shares/:token` | `query_shares:write` | no | no | token, session | A |
| Create a share link | `POST /teams/:teamID/sources/:sourceID/query-shares` | `query_shares:write`, team+source | no | no | token, session | A |

### Admin: users (7 routes)

| Action | Route | Gate | CLI | MCP | Auth today | Tier |
|---|---|---|---|---|---|---|
| List users (team admins) | `GET /users` | `users:read`, `requireAnyTeamAdmin` | no | no | token, session | B |
| List all users | `GET /admin/users` | admin, `users:read` | no | no | token, session | B |
| Create a user | `POST /admin/users` | admin, `users:write`, `requireSessionOrigin` | no | no | token, session (C in P4) | C |
| Get a user | `GET /admin/users/:userID` | admin, `users:read` | no | no | token, session | B |
| Update a user (role, status, name) | `PUT /admin/users/:userID` | admin, `users:write` | no | no | token, session (C in P4) | C |
| Delete a user | `DELETE /admin/users/:userID` | admin, `users:write` | no | no | token, session (C in P4) | C |
| Set a user's password | `POST /admin/users/:userID/password` | admin, `users:write`, `requireSessionOrigin` | no | no | token, session (C in P4) | C |

### Admin: service accounts (9 routes)

| Action | Route | Gate | CLI | MCP | Auth today | Tier |
|---|---|---|---|---|---|---|
| List service accounts | `GET /admin/service-accounts` | admin, `users:read` | no | no | token, session | B |
| Create a service account | `POST /admin/service-accounts` | admin, `users:write` | no | no | token, session (C in P4) | C |
| Delete a service account | `DELETE /admin/service-accounts/:userID` | admin, `users:write` | no | no | token, session (C in P4) | C |
| List its API tokens | `GET /admin/service-accounts/:userID/tokens` | admin, `tokens:read` | no | no | token, session | B |
| Create a token for it | `POST /admin/service-accounts/:userID/tokens` | admin, `tokens:write` | no | no | token, session (C in P4) | C |
| Revoke one of its tokens | `DELETE /admin/service-accounts/:userID/tokens/:tokenID` | admin, `tokens:write` | no | no | token, session (C in P4) | C |
| List its teams | `GET /admin/service-accounts/:userID/teams` | admin, `teams:read` | no | no | token, session | B |
| Add it to a team | `POST /admin/service-accounts/:userID/teams` | admin, `teams:write` | no | no | token, session (C in P4) | C |
| Remove it from a team | `DELETE /admin/service-accounts/:userID/teams/:teamID` | admin, `teams:write` | no | no | token, session (C in P4) | C |

### Admin: teams (4 routes)

| Action | Route | Gate | CLI | MCP | Auth today | Tier |
|---|---|---|---|---|---|---|
| List all teams | `GET /admin/teams` | admin, `teams:read` | no | no | token, session | B |
| List all team memberships | `GET /admin/team-memberships` | admin, `teams:read` | no | no | token, session | B |
| Create a team | `POST /admin/teams` | admin, `teams:write` | no | no | token, session | B |
| Delete a team | `DELETE /admin/teams/:teamID` | admin, `teams:write`, not managed | no | no | token, session | B |

### Teams, members, and source links (9 routes)

| Action | Route | Gate | CLI | MCP | Auth today | Tier |
|---|---|---|---|---|---|---|
| Get a team | `GET /teams/:teamID` | `teams:read`, member | no | no | OAuth, token, session | B |
| Rename or describe a team | `PUT /teams/:teamID` | `teams:write`, not managed, team admin | no | no | token, session | B |
| List team members | `GET /teams/:teamID/members` | `teams:read`, member | no | no | OAuth, token, session | B |
| Add a team member | `POST /teams/:teamID/members` | `teams:write`, team admin | no | no | token, session | B |
| Change a member's role | `PUT /teams/:teamID/members/:userID` | `teams:write`, team admin | no | no | token, session | B |
| Remove a team member | `DELETE /teams/:teamID/members/:userID` | `teams:write`, team admin | no | no | token, session | B |
| List a team's sources | `GET /teams/:teamID/sources` | `sources:read`, member | yes (`sources`) | yes (`get_team_sources`, `get_sources`) | OAuth, token, session | A |
| Link a source to a team | `POST /teams/:teamID/sources` | `teams:write`, team admin | no | no | token, session | B |
| Unlink a source from a team | `DELETE /teams/:teamID/sources/:sourceID` | `teams:write`, team admin | no | no | token, session | B |

### Admin: sources and schema advisor (12 routes)

| Action | Route | Gate | CLI | MCP | Auth today | Tier |
|---|---|---|---|---|---|---|
| List all sources | `GET /admin/sources` | admin, `sources:read` | partial (name lookup in `advisor`) | no | token, session | B |
| Create a source | `POST /admin/sources` | admin, `sources:write` | no | no | token, session | B |
| Validate a connection | `POST /admin/sources/validate` | admin, `sources:write` | no | no | token, session | B |
| Update a source | `PUT /admin/sources/:sourceID` | admin, `sources:write`, not managed | no | no | token, session | B |
| Delete a source | `DELETE /admin/sources/:sourceID` | admin, `sources:write`, not managed | no | no | token, session | B |
| Source stats (admin) | `GET /admin/sources/:sourceID/stats` | admin, `sources:read` | no | no | token, session | B |
| Source activity (admin) | `GET /admin/sources/:sourceID/activity` | admin, `sources:read` | no | no | token, session | B |
| Read schema advice | `GET /admin/sources/:sourceID/advisor` | admin, `sources:read` | yes (`advisor`) | no | token, session | B |
| Refresh schema advice | `POST /admin/sources/:sourceID/advisor/refresh` | admin, `sources:read` | yes (`advisor --refresh`) | no | token, session | B |
| Set advisor schedule | `PUT /admin/sources/:sourceID/advisor/schedule` | admin, `sources:write` | no | no | token, session | B |
| Dismiss a finding | `PUT /admin/sources/:sourceID/advisor/findings/:findingID/dismissal` | admin, `sources:write` | no | no | token, session | B |
| Restore a finding | `DELETE /admin/sources/:sourceID/advisor/findings/:findingID/dismissal` | admin, `sources:write` | no | no | token, session | B |

### Admin: settings, audit, activity, and oversight (13 routes)

| Action | Route | Gate | CLI | MCP | Auth today | Tier |
|---|---|---|---|---|---|---|
| Query activity stats | `GET /admin/query-stats` | admin, `logs:read` | no | no | token, session | B |
| List audit events | `GET /admin/audit-events` | admin, `audit:read` | yes (`audit list`, bare array in JSON v1) | no | token, session | B |
| Export audit events (NDJSON) | `GET /admin/audit-events/export` | admin, `audit:read` | no | no | token, session | B |
| Export provisioning config | `GET /admin/provisioning/export` | admin, `settings:read` | no | no | token, session | B |
| List settings | `GET /admin/settings` | admin, `settings:read` | no | no | token, session | B |
| List settings by category | `GET /admin/settings/category/:category` | admin, `settings:read` | no | no | token, session | B |
| Get a setting | `GET /admin/settings/:key` | admin, `settings:read` | no | no | token, session | B |
| Update a setting | `PUT /admin/settings/:key` | admin, `settings:write` | no | no | token, session (C in P4) | C |
| Reset a setting | `DELETE /admin/settings/:key` | admin, `settings:write` | no | no | token, session (C in P4) | C |
| Send a test email | `POST /admin/settings/test-email` | admin, `requireSession`, alerts enabled | no | no | session only (+ Origin in P4) | C |
| Release check status | `GET /admin/update-status` | admin, `requireSession` | no | no | session only | D (UI-only) |
| Browse all saved queries | `GET /admin/saved-queries` | admin, `saved_queries:read` | no | no | token, session | B |
| Shared-collection pins report | `GET /admin/collection-links/report` | admin, `collections:read` | no | no | token, session | B |

### Explore and source inspection (20 routes)

| Action | Route | Gate | CLI | MCP | Auth today | Tier |
|---|---|---|---|---|---|---|
| Get a source with status | `GET /teams/:teamID/sources/:sourceID` | `sources:read`, team+source | partial (used by `tail`, `sql`; not printed) | partial (`get_team_sources`) | OAuth, token, session | A |
| Source stats | `GET /teams/:teamID/sources/:sourceID/stats` | `sources:read`, team+source | no | no | OAuth, token, session | A |
| Source activity | `GET /teams/:teamID/sources/:sourceID/activity` | `sources:read`, team+source | no | no | OAuth, token, session | A |
| Run a native query | `POST /teams/:teamID/sources/:sourceID/logs/query` | `logs:read`, team+source, queryLimiter | yes (`sql`, `find`) | yes (`query_logs`) | OAuth, token, session | A |
| Paged search & count (VictoriaLogs SSE; 422 elsewhere) | `POST /teams/:teamID/sources/:sourceID/logs/windowed` | `logs:read`, team+source, queryLimiter | no | no | OAuth, token, session | D (`variant_of` `logs/query`) |
| List stream fields | `GET /teams/:teamID/sources/:sourceID/logs/stream-fields` | `logs:read`, team+source, queryLimiter | no | no | OAuth, token, session | A |
| Live tail (SSE) | `GET /teams/:teamID/sources/:sourceID/logs/tail` | `logs:read`, team+source | yes (`tail`) | no | OAuth, token, session | A (`mcp_exempt: stream`) |
| Streamed export | `POST /teams/:teamID/sources/:sourceID/logs/export` | `logs:read`, team+source | yes (`sql --stream`) | no | OAuth, token, session | A (`mcp_exempt: stream`) |
| Cancel a running query | `POST /teams/:teamID/sources/:sourceID/logs/query/:queryID/cancel` | `logs:read`, team+source | no | no | OAuth, token, session | A (`mcp_exempt: sync_call`) |
| Create a CSV export job | `POST /teams/:teamID/sources/:sourceID/exports` | `logs:read`, team+source | yes (`sql --output csv`) | no | OAuth, token, session | A (`mcp_exempt: file_export`) |
| Poll an export job | `GET /teams/:teamID/sources/:sourceID/exports/:exportID` | `logs:read`, team+source | yes (`sql --output csv`) | no | OAuth, token, session | A (`mcp_exempt: file_export`) |
| Download an export | `GET /teams/:teamID/sources/:sourceID/exports/:exportID/download` | `logs:read`, team+source | yes (`sql --output csv`) | no | OAuth, token, session | A (`mcp_exempt: file_export`) |
| Source schema | `GET /teams/:teamID/sources/:sourceID/schema` | `sources:read`, team+source | yes (`schema`, `fields`) | yes (`get_source_schema` + resource) | OAuth, token, session | A |
| Histogram | `POST /teams/:teamID/sources/:sourceID/logs/histogram` | `logs:read`, team+source, queryLimiter | yes (`histogram`) | yes (`get_log_histogram`) | OAuth, token, session | A |
| Log context around a row | `POST /teams/:teamID/sources/:sourceID/logs/context` | `logs:read`, team+source | no | yes (`get_log_context`) | OAuth, token, session | A |
| Translate LogchefQL | `POST /teams/:teamID/sources/:sourceID/logchefql/translate` | `logs:read`, team+source | yes (`explain`) | yes (`translate_logchefql`) | OAuth, token, session | A |
| Validate LogchefQL | `POST /teams/:teamID/sources/:sourceID/logchefql/validate` | `logs:read`, team+source | yes (`explain`) | yes (`validate_logchefql`) | OAuth, token, session | A |
| Run LogchefQL | `POST /teams/:teamID/sources/:sourceID/logchefql/query` | `logs:read`, team+source | yes (`query`, `tail`) | yes (`query_logchefql`) | OAuth, token, session | A |
| Top values of all fields | `GET /teams/:teamID/sources/:sourceID/fields/values` | `logs:read`, team+source, queryLimiter | no | yes (`get_all_field_dimensions`, `top_values`) | OAuth, token, session | A |
| Values of one field | `GET /teams/:teamID/sources/:sourceID/fields/:fieldName/values` | `logs:read`, team+source, queryLimiter | yes (`fields <name>`) | yes (`get_field_values`) | OAuth, token, session | A |

### AI assistants (2 routes)

| Action | Route | Gate | CLI | MCP | Auth today | Tier |
|---|---|---|---|---|---|---|
| Generate SQL from text | `POST /teams/:teamID/sources/:sourceID/generate-sql` | `logs:read`, team+source | no | no | OAuth, token, session | D (agent brings own model) |
| Ask Chef turn (SSE) | `POST /ask-chef/turns` | `requireSession`, queryLimiter | no | no | session only | D (agent uses MCP directly) |

### Saved views (7 routes)

| Action | Route | Gate | CLI | MCP | Auth today | Tier |
|---|---|---|---|---|---|---|
| List saved views | `GET /teams/:teamID/sources/:sourceID/views` | `saved_views:read`, team+source | yes (`views list`) | yes (`list_saved_views`) | OAuth, token, session | A |
| Create a saved view | `POST /teams/:teamID/sources/:sourceID/views` | `saved_views:write`, team+source | no | no | token, session | A |
| Get a saved view | `GET /teams/:teamID/sources/:sourceID/views/:viewID` | `saved_views:read`, team+source | partial (`views list`) | partial (`list_saved_views`) | OAuth, token, session | A |
| Update a saved view | `PUT /teams/:teamID/sources/:sourceID/views/:viewID` | `saved_views:write`, team+source | no | no | token, session | A |
| Delete a saved view | `DELETE /teams/:teamID/sources/:sourceID/views/:viewID` | `saved_views:write`, team+source | no | no | token, session | A |
| Set a default view | `PUT /teams/:teamID/sources/:sourceID/views/:viewID/default` | `saved_views:write`, team+source | no | no | token, session | A |
| Clear a default view | `DELETE /teams/:teamID/sources/:sourceID/views/:viewID/default` | `saved_views:write`, team+source | no | no | token, session | A |

### Saved queries (6 routes)

| Action | Route | Gate | CLI | MCP | Auth today | Tier |
|---|---|---|---|---|---|---|
| List saved queries | `GET /saved-queries` | `saved_queries:read` | yes (`saved-queries`; legacy `collections` alias) | yes (`list_saved_queries` + resource) | OAuth, token, session | A |
| Create a saved query | `POST /saved-queries` | `saved_queries:write` | no | no | token, session | A |
| Get a saved query | `GET /saved-queries/:queryID` | `saved_queries:read` | partial (`get_saved_query` unused in `logchef-core`; `saved-queries <name>` runs via `/resolve`) | yes (`get_saved_query` + resource) | OAuth, token, session | A |
| Update a saved query | `PUT /saved-queries/:queryID` | `saved_queries:write` | no | no | token, session | A |
| Delete a saved query | `DELETE /saved-queries/:queryID` | `saved_queries:write` | no | no | token, session | A |
| Resolve a saved query to a team | `GET /saved-queries/:queryID/resolve` | `saved_queries:read` | yes (`saved-queries <name or id>`) | no | OAuth, token, session | A (`mcp_exempt: cli_team_helper`) |

### Collections (16 routes)

| Action | Route | Gate | CLI | MCP | Auth today | Tier |
|---|---|---|---|---|---|---|
| List collections (auto-creates personal on first call) | `GET /collections` | `collections:read` | no | yes (`list_collections`) | OAuth, token, session | A |
| Get a collection | `GET /collections/:collectionID` | `collections:read` | no | partial (`list_collections`) | OAuth, token, session | A |
| List collection members | `GET /collections/:collectionID/members` | `collections:read` | no | no | OAuth, token, session | B |
| List collection teams | `GET /collections/:collectionID/teams` | `collections:read` | no | no | OAuth, token, session | B |
| List collection items | `GET /collections/:collectionID/items` | `collections:read` | no | no | OAuth, token, session | A |
| Create a collection | `POST /collections` | `collections:write` | no | no | token, session | A |
| Rename a collection | `PUT /collections/:collectionID` | `collections:write` | no | no | token, session | A |
| Delete a collection | `DELETE /collections/:collectionID` | `collections:write` | no | no | token, session | A |
| Add a member | `POST /collections/:collectionID/members` | `collections:write` | no | no | token, session | B |
| Change a member's role | `PUT /collections/:collectionID/members/:userID` | `collections:write` | no | no | token, session | B |
| Remove a member | `DELETE /collections/:collectionID/members/:userID` | `collections:write` | no | no | token, session | B |
| Share with a team | `POST /collections/:collectionID/teams` | `collections:write` | no | no | token, session | B |
| Unshare from a team | `DELETE /collections/:collectionID/teams/:teamID` | `collections:write` | no | no | token, session | B |
| Add a query (pin or managed) | `POST /collections/:collectionID/items` | `collections:write` | no | no | token, session | A |
| Convert a query (pin <-> managed) | `PUT /collections/:collectionID/items/:queryID` | `collections:write` | no | no | token, session | A (S4 for `managed`) |
| Remove a query | `DELETE /collections/:collectionID/items/:queryID` | `collections:write` | no | no | token, session | A |

### Alerts (10 routes)

| Action | Route | Gate | CLI | MCP | Auth today | Tier |
|---|---|---|---|---|---|---|
| List alert rules | `GET /alerts` | `alerts:read`, alerts enabled | yes (`alerts list`) | yes (`list_alerts`) | OAuth, token, session | A |
| Create an alert rule | `POST /alerts` | `alerts:write`, alerts enabled | yes (`alerts create`, `P1` `e61994e8`) | no | token, session | A |
| Test an unsaved rule | `POST /alerts/test` | `alerts:read`, alerts enabled | yes (`alerts test`) | yes (`test_alert`) | OAuth, token, session | A |
| Backtest an unsaved rule | `POST /alerts/backtest` | `alerts:read`, alerts enabled | yes (`alerts backtest`) | yes (`backtest_alert`) | OAuth, token, session | A |
| Get an alert rule | `GET /alerts/:alertID` | `alerts:read`, alerts enabled | yes (`alerts get`, `P1` `e61994e8`) | partial (`list_alerts`) | OAuth, token, session | A |
| Update an alert rule (incl. pause/resume) | `PUT /alerts/:alertID` | `alerts:write`, alerts enabled | yes (`alerts update|pause|resume`, `P1` `e61994e8`) | no | token, session | A |
| Delete an alert rule | `DELETE /alerts/:alertID` | `alerts:write`, alerts enabled | yes (`alerts delete`, `P1` `e61994e8`) | no | token, session | A (S4) |
| Alert history | `GET /alerts/:alertID/history` | `alerts:read`, alerts enabled | yes (`alerts history`, `P1` `e61994e8`) | yes (`get_alert_history`, newest 100) | OAuth, token, session | A |
| Alert instances (per-group state) | `GET /alerts/:alertID/instances` | `alerts:read`, alerts enabled | yes (`alerts instances`, `P1` `e61994e8`) | no | OAuth, token, session | A |
| Resolve a firing alert | `POST /alerts/:alertID/resolve` | `alerts:write`, alerts enabled | yes (`alerts resolve`, `P1` `e61994e8`) | no | token, session | A (S4 single group) |

### Alert silences (4 routes)

| Action | Route | Gate | CLI | MCP | Auth today | Tier |
|---|---|---|---|---|---|---|
| List silences | `GET /alert-silences` | `alerts:read`, alerts enabled | yes (`silences list`) | yes (`list_alert_silences`) | OAuth, token, session | A |
| Create a silence | `POST /alert-silences` | `alerts:write`, alerts enabled | yes (`silences create`, `P1` `e61994e8`) | no | token, session | B (first cut) |
| Update a silence | `PUT /alert-silences/:silenceID` | `alerts:write`, alerts enabled | yes (`silences update`, `P1` `e61994e8`) | no | token, session | B (first cut) |
| Delete a silence | `DELETE /alert-silences/:silenceID` | `alerts:write`, alerts enabled | yes (`silences delete`, `P1` `e61994e8`) | no | token, session | B (first cut) |

### Notification destinations (5 routes)

| Action | Route | Gate | CLI | MCP | Auth today | Tier |
|---|---|---|---|---|---|---|
| List destinations | `GET /notification-destinations` | `destinations:read` | yes (`destinations list`) | yes (`list_destinations`) | OAuth, token, session | A |
| Create a destination | `POST /notification-destinations` | `destinations:write` | no | no | token, session | B |
| Send a test notification | `POST /notification-destinations/test` | `destinations:write` | no | no | token, session | B |
| Update a destination | `PUT /notification-destinations/:destinationID` | `destinations:write` | no | no | token, session | B |
| Delete a destination | `DELETE /notification-destinations/:destinationID` | `destinations:write` | no | no | token, session | B |

### Dashboards (5 routes)

| Action | Route | Gate | CLI | MCP | Auth today | Tier |
|---|---|---|---|---|---|---|
| List dashboards | `GET /dashboards` | `dashboards:read` | yes (`dashboards list`) | yes (`list_dashboards`) | OAuth, token, session | A |
| Create a dashboard | `POST /dashboards` | `dashboards:write` | no | no | token, session | A |
| Get a dashboard and its panels | `GET /dashboards/:dashboardID` | `dashboards:read` | no | yes (`get_dashboard`) | OAuth, token, session | A |
| Update a dashboard (panels, tabs, layout) | `PUT /dashboards/:dashboardID` | `dashboards:write` | no | no | token, session | A |
| Delete a dashboard | `DELETE /dashboards/:dashboardID` | `dashboards:write` | no | no | token, session | A (S4) |

### Scheduled reports (13 routes)

| Action | Route | Gate | CLI | MCP | Auth today | Tier |
|---|---|---|---|---|---|---|
| List reports | `GET /reports` | `reports:read`, reports enabled | yes (`reports list`) | no | token, session | A (`reports:read` in P15) |
| Create a report | `POST /reports` | `reports:write`, reports enabled | no | no | token, session | B (Decision 5) |
| List recipient options | `GET /reports/recipient-options` | `reports:read`, reports enabled | no | no | token, session | A |
| Get a report | `GET /reports/:reportID` | `reports:read`, reports enabled | partial (`reports list`) | no | token, session | A |
| Update a report | `PUT /reports/:reportID` | `reports:write`, reports enabled | no | no | token, session | A (inside-only / S4) |
| Delete a report | `DELETE /reports/:reportID` | `reports:write`, reports enabled | no | no | token, session | B (Decision 5) |
| Pause a report | `POST /reports/:reportID/pause` | `reports:write`, reports enabled | no | no | token, session | A |
| Resume a report | `POST /reports/:reportID/resume` | `reports:write`, reports enabled | no | no | token, session | A (S3/S4 if external) |
| Claim a report | `POST /reports/:reportID/claim` | `reports:write`, reports enabled | no | no | token, session | A (S4 / token) |
| Run a report now | `POST /reports/:reportID/run` | `reports:write`, reports enabled | yes (`reports run`, text only) | no | token, session | A (S3/S4 if external) |
| Render email preview (RFC 0008) | `POST /reports/:reportID/preview` | `reports:read` + `logs:read`, queryLimiter | no | no | token, session | B (no MCP field) |
| List report runs | `GET /reports/:reportID/runs` | `reports:read`, reports enabled | yes (`reports runs`) | no | token, session | A |
| Leave a report (remove self) | `DELETE /reports/:reportID/recipients/me` | `reports:write`, reports enabled | no | no | token, session | B |

### OAuth, Connected Apps, MCP transport, and SPA fallback (15 routes)

| Action | Route | Gate | CLI | MCP | Auth today | Tier |
|---|---|---|---|---|---|---|
| Authorization request (GET) | `GET /oauth/authorize` | public, authLimiter | n/a | n/a | public | D |
| Authorization request (POST) | `POST /oauth/authorize` | public, authLimiter | n/a | n/a | public | D |
| Token exchange and refresh | `POST /oauth/token` | public, authLimiter | n/a | n/a | public | D |
| Revoke a token | `POST /oauth/revoke` | public, authLimiter | n/a | n/a | public | D |
| Authorization server metadata | `GET /.well-known/oauth-authorization-server` | public | n/a | n/a | public | D |
| Protected resource metadata (`/mcp`) | `GET /.well-known/oauth-protected-resource/mcp` | public | n/a | n/a | public | D |
| Protected resource metadata (root) | `GET /.well-known/oauth-protected-resource` | public | n/a | n/a | public | D |
| Read pending consent request | `GET /api/v1/oauth/requests/:requestID` | `requireSession` | no | no | session only | C |
| Approve or deny consent | `POST /api/v1/oauth/requests/:requestID/decision` | `requireSession` + `requireSameOrigin` | no | no | session only | C |
| List connected apps | `GET /me/connected-apps` | `requireSession` | no | no | session only | C |
| Revoke a connected app | `DELETE /me/connected-apps/:grantID` | `requireSession` + `requireSameOrigin` | no | no | session only | C |
| MCP endpoint | `POST /mcp` | Origin allow-list, 1 MiB body limit, OAuth MCP token | n/a | n/a | OAuth (MCP resource) | D |
| MCP endpoint (405) | `GET /mcp` | none | n/a | n/a | public (405) | D |
| MCP endpoint (405) | `DELETE /mcp` | none | n/a | n/a | public (405) | D |
| SPA fallback (`index.html`) | `GET /*` | public | n/a | n/a | public | D |

### Alert preview routes (landed in `P1`, `e61994e8`)

| Action | Route | Gate | CLI | MCP | Auth today |
|---|---|---|---|---|---|
| Preview an alert rule create | `POST /alerts/preview` | `alerts:write`, alerts enabled | yes (`alerts create --dry-run`) | planned (`create_alert` `dry_run`) | token, session |
| Preview an alert rule update | `PUT /alerts/:alertID/preview` | `alerts:write`, alerts enabled | yes (`alerts update --dry-run`) | planned (`update_alert` `dry_run`) | token, session |

### Planned routes from sibling RFC 0004 (accepted, not built)

| Action | Route | Gate | CLI | MCP | Auth today |
|---|---|---|---|---|---|
| Log patterns | `POST /teams/:teamID/sources/:sourceID/logs/patterns` | `logs:read`, team+source | planned `patterns` (LP12) | planned (LP11) | not built |
| Compare two windows | `POST /teams/:teamID/sources/:sourceID/logs/compare` | `logs:read`, team+source | planned `compare` (LP12) | planned (LP11; `compare_windows` compares samples today) | not built |

### Client-side only (16 web UI actions)

Verified across `frontend/src/views/`, `frontend/src/components/`, and
`frontend/src/stores/`. None has a dedicated route and none needs a dedicated
CLI command or MCP tool:

| UI action | Where it lives in `frontend/src/` | What an agent uses instead |
|---|---|---|
| Explore template variable input & substitution | `stores/variables.ts`, `components/query-editor/VariableConfigSheet.vue`, `VariablesPanel.vue` | `--var` on `saved-queries`; MCP tools pass final query |
| Table column picker, order, sort, wrap, density | `composables/useColumnState.ts`, `views/explore/table/TableControls.vue` (`localStorage`) | Saved view routes (`views create/update`) |
| Unsaved query draft per team and source | `stores/explore.ts` (`localStorage`) | None needed |
| Explore URL state and "Copy page link" | `views/explore/components/ExploreTopBar.vue`, `components/command-palette/CommandPalette.vue` | `logchef open` builds the same URL |
| "Copy CLI command" | `views/explore/components/ExploreTopBar.vue` | None needed |
| Copy cell, field, row JSON, schema, or advisor snippet | `views/explore/table/data-table.vue`, `ExpandedRowFields.vue`, `SourceInspectionSchema.vue`, `SourceInspectionAdvisor.vue` | `--output json` / tool output |
| Click-to-filter cell value (include/exclude into query) | `views/explore/table/CellContextMenu.vue` | Pass filter directly in LogchefQL query |
| Live tail pause, resume, clear, client filter | `views/explore/components/LiveTailPanel.vue` | `logchef tail` + shell pipes |
| Command palette (`Cmd+K`) jump, theme, timezone, implicit query | `components/command-palette/CommandPalette.vue`, `palette.ts` | Direct CLI subcommands / MCP tools |
| Dashboard time range, auto-refresh, timezone, and unsaved panel/tab/layout draft | `stores/dashboards.ts`, `DashboardToolbar.vue`, `PanelBuilderDrawer.vue`, `DashboardTabs.vue` | Query routes per panel; `dashboards update` (`P14`) for whole-doc save |
| Duplicate flows (alert, source, silence, destination, report, dashboard, saved view) | `AlertCreate.vue`, `AddSource.vue`, `DashboardsList.vue`, `ReportsList.vue`, etc. (client prefill -> normal `POST`) | `get`, edit JSON, `create` |
| Move saved query between collections | `views/library/CollectionDetailPane.vue` (add to target, remove from source) | Two calls (`add` + `remove`) |
| Bulk add team members | `views/access/teams/AddMembersDialog.vue` (loop of `POST /teams/:id/members`) | Shell loop over `logchef teams members add` |
| Theme, recent time ranges, recent sources, last team/source, list search/sort | `stores/theme.ts`, `DateTimePicker.vue`, `lib/recentSources.ts`, `stores/context.ts`, `useTableSearchSort.ts`, `stores/preferences.ts` | UI-only (CLI has `logchef config`) |
| Ask Chef client transcript and evidence chips | `stores/askChef.ts`, `components/ask-chef/*` | Agent holds its own conversation state |
| "View logs", "Investigate", and "Schedule report" cross-links | `AlertDetail.vue`, `DashboardToolbar.vue`, `CollectionDetailPane.vue` | `get_alert_history` -> query tool / `reports create` |
