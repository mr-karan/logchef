---
title: Configuration
head:
  - tag: title
    content: "Server Configuration Reference | Logchef"
description: Configure Logchef's server, authentication, and runtime settings using a TOML file and LOGCHEF_ environment variable overrides.
---

Logchef uses a minimal TOML configuration file for bootstrap settings, with runtime configuration managed through the Admin Settings UI. This guide explains the essential configuration options and how to manage non-essential settings through the web interface.

## Configuration Architecture

Logchef separates configuration into two categories:

**Essential (Bootstrap) Settings** - Required in `config.toml`:
- Server connection details (port, host)
- Metadata database (`sqlite` or `postgres`)
- Authentication (`[oidc]` or `[auth.local]`)
- Admin user emails and API token secret
- Logging configuration

**Runtime Settings** - Managed via Admin Settings UI:
- Alerting configuration (SMTP settings, intervals, timeouts)
- AI/LLM settings (API keys, models, endpoints)
- Session management (duration, concurrency)
- Frontend URL (public URL of the web UI)

On first boot, Logchef seeds the database with values from `config.toml`. After that, runtime settings are stored in the database and managed through the Admin Settings UI at **Administration → System Settings**.

## Essential Configuration

These settings must be present in `config.toml` for Logchef to start:

## Server Settings

Configure the HTTP server and frontend settings:

```toml
[server]
# Port for the HTTP server (default: 8125)
port = 8125

# Host address to bind to (default: "0.0.0.0")
host = "0.0.0.0"

# Public URL of the web UI, e.g. "https://logs.example.com". Used for login
# redirects and share links. To serve Logchef under a subpath, include it:
# "https://example.com/logchef". See Operations → Reverse Proxy.
frontend_url = ""

# HTTP server timeout for requests (default: 15m). Must exceed preview and
# export execution ceilings.
http_server_timeout = "15m"

# Send session cookies only over HTTPS (default: true). Set to false when
# serving Logchef over plain HTTP, otherwise browsers drop the cookie.
secure_cookie = true

# Trusted reverse-proxy IPs/CIDRs for client-IP resolution. Empty (default)
# trusts no proxy — the client IP is the direct connection peer. Set to your
# reverse proxy's address(es) to resolve the real client from proxy_header.
trusted_proxies = []
# Forwarding header read for the client IP, ONLY when the direct peer is one of
# trusted_proxies (otherwise ignored, so untrusted callers can't spoof it).
proxy_header = "X-Forwarded-For"

# Canonical external origin of this instance, for example
# "https://logs.example.com". Required when [auth.oauth] is enabled.
# Origin only: scheme, host, and optional port. No path, no trailing slash.
# Must be https, except on localhost, 127.0.0.1, or ::1.
public_url = ""

# Origin that browsers use for the OAuth sign-in pages, when it differs from
# public_url. Optional. Same rules as public_url. Unset means public_url.
browser_url = ""

# Check for a new stable release about once a day (default: true).
# See "Update checks and privacy" below.
check_updates = true
```

`public_url` is separate from `frontend_url`. `frontend_url` builds links in the UI and can include a subpath. `public_url` is the OAuth issuer. [Logchef OAuth](#logchef-oauth) does not work under a subpath.

:::note[Client IP behind a proxy]
`trusted_proxies` is what lets client-IP features (e.g. per-IP rate limiting)
work behind a reverse proxy. List only your proxy's own address(es), and make
sure that proxy **overwrites** the forwarding header rather than appending a
client-supplied one — otherwise the client IP can be spoofed. Invalid entries or
a `0.0.0.0/0` wildcard fail startup.
:::

To run Logchef under a subpath such as `https://example.com/logchef/`, refer to
[Reverse Proxy](/operations/reverse-proxy/#under-a-subpath).

## Update checks and privacy

Logchef checks for new stable releases about once a day. When a newer release
exists, global admins see a notice on the **Admin overview** page with a link
to its release notes. Logchef never downloads or installs anything.

### What Logchef sends

Logchef sends one HTTPS `GET` request, over HTTP/1.1, to:

```
https://updates.logchef.app/v1/latest.json
```

The request has these headers and no others:

- `Host: updates.logchef.app`.
- `User-Agent: Logchef/<version>`, the version that is running. For example,
  `Logchef/2.9.0`.
- `Accept: application/json`.
- `Connection: close`. Each check opens a new connection.

The request has no query string and no body.

If you set `HTTPS_PROXY`, Logchef first sends a `CONNECT` request for
`updates.logchef.app:443` to your proxy. Only your proxy receives this
request. It has Go's default `User-Agent`. If the proxy URL contains a user
name and password, it also has a `Proxy-Authorization` header with them. The
`GET` request then goes through the encrypted tunnel with only the headers
above.

### What Logchef never sends

Logchef does not send the feed an installation ID, a user ID, a hostname, an
instance URL, the OS or CPU architecture, logs, queries, counts of users or
sources, cookies, or credentials.

### When Logchef checks

- The first check happens at a random time 10 to 20 minutes after the server
  starts to listen.
- After that, Logchef checks every 24 hours, plus or minus up to 1 hour.
- Logchef sends at most one request per check and does not retry a failed
  check. It waits for the next scheduled check.
- Each server process checks on its own. Two replicas send two requests.

Only release builds check. Development builds, prereleases, snapshot builds,
and images built without a version do not.

### What happens with the answer

The feed returns one JSON object, for example `{"version":"v2.9.1"}`. Logchef
compares this version with its own version. It makes the release notes link
to the official GitHub repository itself. The feed does not supply links or
instructions.

Logchef keeps the last answer in memory for up to 72 hours. It does not store
the answer in the database. The admin page reads this cached answer through
`GET /api/v1/admin/update-status`. Opening the page never sends a request to
the feed.

### Who sees the request

Cloudflare serves the feed. Cloudflare sees the IP address that connects,
which is the egress address of your server or proxy. The maintainers use
Cloudflare's aggregate traffic statistics to gauge how many servers run
Logchef. These statistics can include the version in the `User-Agent`.

### Turn off update checks

Set `check_updates = false` in the `[server]` section:

```toml
[server]
check_updates = false
```

Or set the environment variable:

```bash
LOGCHEF_SERVER__CHECK_UPDATES=false
```

With the Helm chart, set `logchef.config.server.check_updates: false`.

Logchef reads this setting only at startup. Restart Logchef after you change
it. To make sure that a new server never sends a request, set it before the
first start.

### Network access

To get release notices, Logchef needs outbound HTTPS (port 443) to
`updates.logchef.app`. Logchef uses the `HTTPS_PROXY` and `NO_PROXY`
environment variables. It verifies the TLS certificate and does not follow
redirects. It reads at most 16 KiB of the answer.

Air-gapped servers start and run normally. A failed check writes one debug log
line and has no effect on the health endpoint.

## Database configuration

Logchef stores application metadata in SQLite (default) or Postgres. See
[Database Backends](/operations/database-backends/) for Postgres configuration,
multi-replica setup, and the UTF-8 encoding requirement.

```toml
[database]
# "sqlite" (default) or "postgres"
driver = "sqlite"

[sqlite]
# Path to the SQLite database file (default: "local.db")
path = "local.db"
```

## Authentication

### OpenID Connect (OIDC)

Configure your SSO provider (example using Dex). When `[auth.local]` is enabled,
the `[oidc]` section is optional; once `provider_url` is set, `auth_url`,
`token_url`, `client_id`, and `redirect_url` are all required.

```toml
[oidc]
# URL of your OIDC provider
provider_url = "http://dex:5556/dex"

# Authentication endpoint URL (required when OIDC is configured)
auth_url = "http://dex:5556/dex/auth"

# Token endpoint URL (required when OIDC is configured)
token_url = "http://dex:5556/dex/token"

# OIDC client credentials
client_id = "logchef"
client_secret = "logchef-secret"

# Callback URL for OIDC authentication
# Must match the URL configured in your OIDC provider
redirect_url = "http://localhost:8125/api/v1/auth/callback"

# Required OIDC scopes
scopes = ["openid", "email", "profile"]

# Keep false unless your OIDC provider omits email_verified while verifying
# email addresses by other means. Missing/null email_verified is allowed only
# when this is true; explicit email_verified=false is always rejected.
skip_email_verified_check = false

# Optional override of accepted ID-token issuers (empty accepts only the
# issuer from provider_url discovery).
allowed_issuers = []
```

`oidc.skip_email_verified_check` is useful for providers such as Cloudflare Access that do not emit
the `email_verified` claim. It does not bypass an explicit `email_verified=false` response.

At startup Logchef fetches `provider_url` discovery. If the provider is unreachable, Logchef retries
for up to 60 seconds, then exits with an error so your supervisor (Docker, systemd, Kubernetes) can
restart it.

### Logchef OAuth

Logchef OAuth lets the [Logchef CLI](/integration/cli/) and AI assistants sign in with a browser consent, instead of a copied API token. The same server also serves the [MCP endpoint](/integration/mcp-server/) at `/mcp`. OAuth is **off by default**. When it is off, no OAuth route, metadata, or `/mcp` endpoint exists.

Users still sign in to Logchef with OIDC or local login. OAuth adds a consent step on top. Logchef OAuth does not replace your SSO provider.

To enable it, set `server.public_url` and turn on `auth.oauth`:

```toml
[server]
public_url = "https://logchef.example.com"

[auth.oauth]
enabled = true
```

Environment variables: `LOGCHEF_SERVER__PUBLIC_URL`, `LOGCHEF_AUTH__OAUTH__ENABLED=true`.

When OAuth is off, `/mcp` and every unknown `/.well-known/*` path return `404`.

Logchef refuses to start when OAuth is on and `public_url` is missing or invalid. It must be an origin with `https`. Plain `http` is allowed only for `localhost`, `127.0.0.1`, and `::1`. A path (a subpath deployment) is not supported with OAuth. Set `public_url` to the address that users and agents type in a browser or an MCP client. A mismatch makes sign-in fail, because the issuer must equal the address the client uses. If browsers and agents use different hosts, refer to [Split deployments](#split-deployments).

Behind a reverse proxy, the proxy must forward `/oauth/*`, `/.well-known/oauth-*`, and `/mcp` to Logchef. Refer to [Reverse Proxy](/operations/reverse-proxy/).

#### Built-in clients

Two clients are built in. You do not configure them.

| Client ID | For | Tokens work at | Callback |
|-----------|-----|----------------|----------|
| `logchef-cli` | The Logchef CLI | `/api` | `http://127.0.0.1:<port>/callback` |
| `logchef-mcp` | Claude Code, Codex, Cursor desktop | `/mcp` | `http://localhost:<port>/callback`, `127.0.0.1`, or `[::1]` |

You cannot reuse these IDs in your own client list.

#### Hosted clients

A hosted assistant, such as Claude.ai or ChatGPT, runs in a vendor's cloud. It cannot use a loopback callback. Add one `[[auth.oauth.clients]]` entry for each host, with the exact callback URL:

```toml
[[auth.oauth.clients]]
id = "claude"
name = "Claude"
redirect_uris = ["https://claude.ai/api/mcp/auth_callback"]

[[auth.oauth.clients]]
id = "chatgpt"
name = "ChatGPT"
redirect_uris = ["https://chatgpt.com/connector_platform_oauth_redirect"]

[[auth.oauth.clients]]
id = "cursor-web"
name = "Cursor"
redirect_uris = ["https://www.cursor.com/agents/mcp/oauth/callback"]
```

| Setting | Description |
|---------|-------------|
| `id` | Client ID that you enter in the host. Must be unique. Cannot be `logchef-cli` or `logchef-mcp`. |
| `name` | Name shown on the consent page. |
| `redirect_uris` | Exact callback URLs. Each must be an absolute `https` URL without a fragment. Matching is exact. |

Hosted clients are public clients. They use PKCE, and they have no client secret. They can get tokens for `/mcp` only. Refer to [Agent Setup](/integration/agent-setup/) for the host-side steps.

To let a browser-based MCP tool call `/mcp` from another origin, list that origin in `auth.oauth.mcp_allowed_origins`. Requests with no `Origin` header, such as those from desktop clients, are always allowed.

```toml
[auth.oauth]
enabled = true
mcp_allowed_origins = ["https://inspector.example.com"]
```

#### Split deployments

Some deployments put the web UI behind an SSO proxy, and serve the API on a second host that CLIs and agents reach directly. Set `server.browser_url` for this case:

```toml
[server]
# Issuer and machine origin: metadata, token, revocation, /mcp, and the "iss" value.
public_url = "https://logchef-api.example.com"
# Browser origin: authorize, consent, and connected apps.
browser_url = "https://logchef.example.com"
# The web UI, the OIDC login callback, and the session cookie stay on the UI host.
frontend_url = "https://logchef.example.com"

[auth.oauth]
enabled = true
```

Environment variables: `LOGCHEF_SERVER__PUBLIC_URL`, `LOGCHEF_SERVER__BROWSER_URL`.

| Item | Host |
|------|------|
| Issuer, `iss` on every redirect, token endpoint, revocation endpoint, protected resource metadata, `/mcp`, `/api` | `public_url` (API host) |
| `authorization_endpoint` in the metadata, the consent page, Settings → Connected apps | `browser_url` (UI host) |

`browser_url` must follow the same rules as `public_url`: an origin only, with `https` (or `http` on a loopback host). Logchef checks it only when OAuth is enabled. If `browser_url` is unset, one host serves everything, and `public_url` is used for the browser pages too.

The user's browser goes to the UI host to sign in and approve. The CLI or agent talks to the API host for tokens and tool calls. A request for `/oauth/authorize` on the API host is answered with a redirect to the consent page on the UI host. For the paths that each host must pass, refer to [Reverse Proxy](/operations/reverse-proxy/#split-ui-and-api-hosts).

#### What users can do

- Each agent connection shows in **Settings → Connected apps**, where the user can revoke temporary write access (keeping reads alive) or revoke the entire app.
- Access tokens last 10 minutes. Refresh tokens last 30 days.
- OAuth sign-ins are read-only by default. Users can explicitly opt in to temporary write areas on the consent screen (currently `alerts:write` for inside-only alert rules via `logchef auth --allow-writes alerts`). Write access expires after `auth.oauth.write_grant_ttl` (default `24h`, max `72h`) and is checked on every request.
- OAuth grants never receive global-admin bypasses, admin routes, silences, deletes, or outside notification destinations.

#### Temporary write grant settings

Static TOML config options under `[auth.oauth]`:

| Setting | Default | Description |
|---------|---------|-------------|
| `auth.oauth.allow_writes` | `true` | Immutable config floor for OAuth write grants. Set to `false` (`LOGCHEF_AUTH__OAUTH__ALLOW_WRITES=false`) to disable OAuth writes regardless of database settings. |
| `auth.oauth.write_grant_ttl` | `24h` | Lifetime of temporary write access on an OAuth grant (maximum `72h`). |

Global admins can also toggle two runtime switches in **Admin → System Settings → Authentication** (browser-session only):

| Setting | Default | Description |
|---------|---------|-------------|
| `oauth.writes_enabled` | `true` | Master kill switch for all OAuth step-up write grants. Turning it off causes `/oauth/authorize` to reject write scopes, hides write scopes from OAuth metadata documents, and strips write scopes from active tokens within seconds across replicas (fail-closed on settings read errors). |
| `oauth.allow_dcr_writes` | `false` | Controls whether dynamically registered OAuth clients may request or exercise write scopes (Logchef has no dynamic client registration endpoint yet; dynamic clients remain read-only unless both switches are `true`). |

#### Local development

To test OAuth with the Vite dev server, set `public_url` to the Vite address. The dev server proxies the OAuth endpoints and metadata to the backend, so the issuer, the consent page, and the browser origin all match.

```toml
[server]
public_url = "http://localhost:5173"

[auth.oauth]
enabled = true
```

Without Vite, build the UI with `just build`, and set `public_url` to the backend address, for example `http://localhost:8125`.

### Local authentication (run without OIDC)

Logchef can run without an external identity provider. Enable built-in
email+password authentication and bootstrap an admin at startup:

```toml
[auth.local]
enabled = true
admin_email = "admin@example.com"
# Prefer the environment variable below over committing a password to a file.
# Minimum 10 characters. Stored as a bcrypt hash; the plaintext is never logged.
admin_password = "change-me-please"
```

Or via environment variables:

```bash
LOGCHEF_AUTH__LOCAL__ENABLED=true
LOGCHEF_AUTH__LOCAL__ADMIN_EMAIL=admin@example.com
LOGCHEF_AUTH__LOCAL__ADMIN_PASSWORD=change-me-please
```

When local auth is enabled the whole `[oidc]` section becomes optional. The
login page shows an email/password form (and the SSO button too, if OIDC is
also configured). The bootstrap admin is created (or its password updated)
on every startup, so rotating the password is just a config change + restart.
The login endpoint is rate limited per IP and per email.

#### Passwords for other users

With local auth enabled, a global admin can give any user a password, and
users can change their own:

- **New user:** Access → People → **Add user** has optional **Password** and
  **Confirm password** fields. Leave them empty for a user who signs in with
  SSO only.
- **Existing user:** the row menu's **Set password** sets or replaces the
  password, after a confirmation. This ends every session the user has.
- **Your own password:** **Settings → Password** asks for the current password.
  The change signs out your other browsers and devices and keeps the session
  you made it from. Admins change their own password here too, not from the
  user list. Users who have no password (SSO only) cannot set one themselves.

Passwords need at least 10 characters and at most 72 bytes, the bcrypt input
limit. Most non-Latin characters take 2 to 4 bytes. A longer password is
rejected, never truncated. Logchef stores only the bcrypt hash and never
returns it.

Neither a reset nor a change revokes the user's API tokens. If they may be
compromised, the user deletes them in **Settings → Profile**.

The bootstrap admin from `admin_email` is the exception: startup overwrites its
password from `admin_password` on every restart, so the UI and API refuse to
change it. Rotate it in the config and restart.

Other details:

- Creating, updating, or deleting users, setting passwords, creating or
  revoking API tokens, managing service accounts and their team memberships,
  and changing or testing system settings are human-only: they require a
  browser session in the web UI (`/admin/users`, `/admin/service-tokens`,
  `/settings/profile`, `/settings/password`, `/admin/settings`). API tokens
  (including `*`) receive `401` with `error_type: "session_required"` and a
  message naming the web UI page. Read endpoints (`GET /admin/users*`,
  `GET /admin/service-accounts*`, `GET /me/tokens`, `GET /admin/settings*`)
  remain readable with API tokens.
- The self-service password change has the same limits as sign-in, 5 attempts
  per account and 10 per IP per minute, counted separately from sign-in
  attempts. A wrong current password gets the same error every time.
- All session-only mutation endpoints require a matching browser `Origin`
  header (derived from `server.browser_url`, falling back to
  `server.public_url`, or matched against the request `Host` when neither is
  set and OAuth is off) and `Content-Type: application/json` on requests with
  a body.
- Each write checks the user again under a row lock. A self-service change
  that races an admin reset or another change fails with `409` and leaves the
  winning password in place. A sign-in that checked a password just before a
  reset does not get a session.
- Declarative provisioning does not manage passwords. A provisioned user can
  be given a password in the same way.
- With local auth off, the password fields are hidden and the password
  endpoints answer 404.
- Each set or change is recorded in the [audit log](/operations/audit-log/#actions)
  as `user_password.set` or `user_password.change`. A password given when the
  user is created is recorded in that `user.create` event, with
  `detail.local_login` set to `true`. No event holds the password or its hash.
  The event is stored in the same transaction as the password, so if it
  cannot be stored the password does not change and the request answers
  `503`.

| Endpoint | Body | Who |
|----------|------|-----|
| `POST /api/v1/admin/users` | optional `password` | Global admin, browser session only (`/admin/users`) |
| `POST /api/v1/admin/users/{id}/password` | `password` | Global admin, browser session only, not for their own account (`/admin/users`) |
| `PUT /api/v1/me/password` | `current_password`, `new_password` | The signed-in user, browser session only (`/settings/password`) |

### SSO auto-provisioning (JIT user creation)

By default, an OIDC login from a user who doesn't already exist in Logchef is
rejected with "user not found": someone has to create the user first (via the
admin UI or [declarative provisioning](/getting-started/provisioning/)).
**Auto-provisioning** removes that step for your own company domain: a
first-time OIDC login from an allowed email domain creates the user on the
spot.

```toml
[auth.auto_provision]
# Off by default.
enabled = true
# Email domains eligible for auto-provisioning. Matching is an exact,
# case-insensitive comparison against the domain part of the OIDC email
# claim — no subdomain or wildcard matching. Required (non-empty) when enabled;
# startup fails otherwise.
allowed_domains = ["example.com"]
# Optional: team IDs the new user is added to, as role "member". Best-effort —
# a nonexistent team ID is logged and skipped, it never fails the login.
default_team_ids = [1]
```

Or via environment variables:

```bash
LOGCHEF_AUTH__AUTO_PROVISION__ENABLED=true
LOGCHEF_AUTH__AUTO_PROVISION__ALLOWED_DOMAINS="example.com"
LOGCHEF_AUTH__AUTO_PROVISION__DEFAULT_TEAM_IDS="1"
```

Behavior notes:

- Auto-provisioned users are always created as regular, active **members**,
  never admins. Admin access still comes only from `auth.admin_emails`.
- Provisioning runs **after** the `email_verified` claim check, so an
  unverified email can never mint a user.
- The created users are **unmanaged** with respect to
  [declarative provisioning](/getting-started/provisioning/): the reconciler
  never adopts, updates, or prunes them, and admins can edit them freely.
- Applies to the **browser OIDC login** only.

### Auth Settings

Configure authentication behavior:

```toml
[auth]
# List of email addresses that have admin privileges (required)
admin_emails = ["admin@corp.internal"]

# Secret key for API token hashing (required, min 32 characters)
# Generate with: openssl rand -hex 32
api_token_secret = "your-secret-key-minimum-32-characters-long"
```

**Note:** Session duration, concurrent session limits, and default token expiry are managed via the Admin Settings UI under Authentication settings.

The concurrent session limit (`auth.max_concurrent_sessions`) defaults to 1, so signing in on a second browser or device ends the first session. The browser whose session ended returns to the sign-in page with the message "Your session ended. Sign in again." and, after signing in, goes back to the page it was on.

## Logging

Configure application logging:

```toml
[logging]
# Log level: "debug", "info", "warn", "error"
level = "info"
```

### Query settings

Control interactive query limits separately from streaming downloads.

```toml
[query]
# Browser Run defaults to small previews and caps large responses.
default_preview_limit = 1000
max_preview_limit = 100000
max_response_bytes = 67108864
default_timeout_seconds = 30
max_timeout_seconds = 300
# Whole-call limit for one MCP tool call. Default 60. Capped by max_timeout_seconds.
mcp_call_timeout_seconds = 60
max_concurrent_per_user = 3
max_concurrent_global = 30
# ClickHouse max_memory_usage of a LogchefQL aggregation. Default 2 GiB. A lower
# limit of the source or the ClickHouse user wins.
aggregation_max_memory_bytes = 2147483648

[export]
# Stable identity unique to this replica. Empty keeps age-based cleanup only.
instance_id = ""
# Download jobs use this separate, higher cap and keep completed artifacts briefly.
max_rows = 1000000
default_timeout_seconds = 120
max_timeout_seconds = 600
max_concurrent_per_user = 1
max_concurrent_global = 5
artifact_ttl = "24h"
formats = ["csv", "ndjson"]

[shares]
default_ttl = "720h"
max_query_text_bytes = 1048576
```

`query.mcp_call_timeout_seconds` ends one whole [MCP](/integration/mcp-server/) tool call. It also frees the query slot of a call that a client abandoned. The effective value is never above `query.max_timeout_seconds`. The HTTP API is not affected. Environment variable: `LOGCHEF_QUERY__MCP_CALL_TIMEOUT_SECONDS`.

The UI uses preview limits for Run and export limits for Download.

**Environment variables:** `LOGCHEF_QUERY__MAX_PREVIEW_LIMIT=100000`, `LOGCHEF_EXPORT__MAX_ROWS=1000000`

### Live tail settings

Controls the `/logs/tail` SSE streams that power the explorer's **Live** toggle.
ClickHouse and Grafana Loki sources are polled every `poll_interval`;
VictoriaLogs sources stream natively. The other settings are admission
guardrails shared by all three backends.

```toml
[tail]
poll_interval = "2s"
max_per_user = 2
max_global = 20
# Kept under [server] http_server_timeout (15m default) — the write deadline
# caps any single response, tails included. Clients re-arm on end.
session_ttl = "14m"
max_rows_per_sec = 100
lookback_margin = "5s"
```

Each ClickHouse and Grafana Loki poll rescans `lookback_margin` behind the cursor
to catch late arrivals. Entries with timestamps older than that window can be
missed. While a ClickHouse tail finds nothing new, it reads the older part of
the window less often, so a very late row can take a few more polls to appear.
A ClickHouse tail remembers at most 25,000 rows of the window, to bound its
memory. When more rows than that match, the window becomes as short as the rows
it remembers: no row appears twice, but late arrivals can be missed. With the
default `5s` that takes more than 5,000 matching rows per second; with `60s`,
more than about 400. A filter that matches fewer rows avoids it.
The rescan cannot be turned off: an unset, zero or negative duration
uses the default of `5s`. Set `LOGCHEF_TAIL__LOOKBACK_MARGIN` to override the
TOML value. VictoriaLogs ignores this setting.

**Environment variables:** `LOGCHEF_TAIL__MAX_PER_USER=4`, `LOGCHEF_TAIL__SESSION_TTL=20m`

### Rate limiting

Sliding-window request limits: per-IP (plus an optional global cap) on the
unauthenticated auth/token endpoints, and per-user on the query endpoints.
The limiter adds the current count to the previous window count weighted by the
fraction of the current minute remaining. Colliding keys share a budget, so
collisions can cause extra rejections.
A burst at a minute boundary can admit up to twice the limit within 60 seconds,
while the sustained rate stays at the limit.
**Off by default**. Enable it deliberately (see the proxy note below).

```toml
[rate_limit]
enabled = false
auth_per_ip_per_minute    = 20     # /auth/login, /auth/callback, /oauth/authorize, /oauth/token, ...
auth_global_per_minute    = 300    # 0 disables the global cap
query_per_user_per_minute = 120    # /logs/query, /logs/histogram, field values
```

**Environment variables:** `LOGCHEF_RATE_LIMIT__ENABLED=true`, `LOGCHEF_RATE_LIMIT__AUTH_PER_IP_PER_MINUTE=30`

Rejections return HTTP 429 and increment the `logchef_rate_limit_rejections_total{scope}` metric.

:::caution[Behind a reverse proxy]
The per-IP limiter keys on the resolved client IP. Behind a reverse proxy, set
`server.trusted_proxies` to the proxy's exact IP or CIDR and ensure the proxy
overwrites `server.proxy_header` (default `X-Forwarded-For`). Logchef ignores
the forwarding header from untrusted peers, preventing callers from spoofing
their address. Leave per-IP limiting off until trusted-proxy resolution is
configured; the global auth cap and per-user query limit remain usable.
:::

### Public demo read-only mode

For an internet-facing showcase, Logchef can make its metadata control plane
read-only while keeping authentication, source reads, LogchefQL/native queries,
windowed search, histograms, AI query generation, Ask Chef, alert test queries
and backtests, and live exploration available:

```toml
[demo]
read_only = true
```

Or set `LOGCHEF_DEMO__READ_ONLY=true`. The server advertises this mode through
`/api/v1/meta`, so the web UI displays a persistent explanation and removes
dashboard mutation controls. Blocked metadata writes return HTTP 403 with
`error_type: DEMO_INSTANCE`.

For an intentional public demo, `show_login_credentials = true` lets Logchef
expose the configured `[auth.local]` email and password through
`/api/v1/meta` so the login page can display and prefill them at runtime. You
can also set `LOGCHEF_DEMO__SHOW_LOGIN_CREDENTIALS=true`. This option is off by
default. **Enabling it publicly exposes the configured local authentication
credentials to every visitor**, so never enable it for a normal deployment or
with credentials that must remain secret.

```toml
[demo]
read_only = true
show_login_credentials = true
```

Browser-only preferences such as theme, timezone, view mode, and the fields
panel remain usable. They are saved to local storage instead of the shared demo
account, so one visitor cannot change another visitor's interface.

Successful queries still increment privacy-safe daily usage and latency
aggregates. Raw query text and per-visitor history are neither retained nor
returned, including from the admin activity view.

If an internal bootstrap job needs to refresh seeded demo resources after an
upgrade, set `LOGCHEF_DEMO__PROVISIONING_TOKEN` and send the same secret in the
`X-Logchef-Demo-Provisioning-Token` header. Keep this header private to the
internal job; do not add it in a public reverse proxy.

This mode is intended for a shared public demo, not as a substitute for normal
role-based access control. Keep datasource credentials read-only and retain
reverse-proxy rate limits for public traffic.

### Dashboard result cache

Dashboards auto-refresh every panel on an interval, so a dashboard with *N*
panels open by *M* viewers can generate up to *N×M* backend queries per refresh
cycle. A shared, server-side result cache collapses that into one backend hit
per panel per TTL window: the first request fills the cache, and every other
request in that window is served the stored result.

Caching is **per dashboard**: each dashboard's TTL lives in its own settings
(default 10m; `0` disables caching for that dashboard). Only dashboard panel
requests are cached — explorer and other ad-hoc queries are never cached. The
`[dashboard_cache]` section sets the server-wide switch and bounds.

```toml
[dashboard_cache]
# Master switch for the per-dashboard result cache.
enabled = true
# Default TTL applied when a dashboard does not set its own (client default mirror).
default_ttl = "10m"
# Hard clamp on any dashboard's requested TTL.
max_ttl = "1h"
# Total encoded bytes held across all cache entries (64 MiB).
max_bytes = 67108864
# Per-response cap; responses larger than this bypass the cache instead of being stored (4 MiB).
max_entry_bytes = 4194304
# Maximum number of cache entries.
max_entries = 1024
# Bounds concurrent distinct datasource fills. Worst-case in-flight buffering is
# max_concurrent_fills × max_entry_bytes.
max_concurrent_fills = 8
```

**Environment variables:** `LOGCHEF_DASHBOARD_CACHE__ENABLED=false`, `LOGCHEF_DASHBOARD_CACHE__MAX_TTL=30m`

### Audit log

Bounds the `audit_events` table and controls the `audit` JSON log line. These
keys live in `config.toml` or `LOGCHEF_AUDIT__*` variables, not in the Admin
Settings UI. See [Audit Log](/operations/audit-log/#configuration) for details.

```toml
[audit]
retention_days = 30
max_rows = 1000000
log_events = true
```

### Background jobs

Alert evaluation runs on the background job runner. Each alert rule is a job with
its own frequency (at least 10 seconds), and every replica with jobs enabled
claims due jobs, so one replica runs each tick.

```toml
[jobs]
enabled = true        # false: this replica serves HTTP and runs no jobs
poll_interval = "2s"  # how often the replica looks for due jobs

[alerts]
max_concurrent_evaluations = 4  # alert rules this replica evaluates at once
```

A rule whose evaluation takes longer than 2 seconds uses a second set of
`max_concurrent_evaluations` slots, and starts there from its next run until it
is quick again. Slow rules then wait only for each other. With the default, a
replica runs at most 4 quick and 4 slow evaluations at once.

These are static settings: they live in `config.toml` or `LOGCHEF_` variables,
not in the Admin Settings UI.

### Scheduled reports

[Scheduled reports](/features/scheduled-reports/) email dashboards and saved
queries through the SMTP settings of **Alerts**, and send on the background
job runner.

```toml
[reports]
enabled = true                  # false: the report routes answer 503 and nothing sends
query_budget = "5m"             # time one run may spend on queries, 1m to 30m
max_concurrent_runs = 2         # runs this replica executes at once; later runs wait
max_attachment_bytes = 5242880  # largest CSV attachment before encoding (5 MiB)
```

A `query_budget` outside 1 to 30 minutes stops the server at startup. A run
then has 5 more minutes to deliver. The scheduler does not run when
`demo.read_only` is set.

## Runtime Configuration (Admin Settings UI)

The following settings are managed through the web interface at **Administration → System Settings** after first boot. You can optionally set initial values in `config.toml` which will be seeded to the database on first boot.

![Animated walkthrough of the Admin Settings UI across the AI, alerting, and authentication tabs](/screenshots/settings.gif)

<div id="ai-sql-generation"></div>

### AI query generation

Configure AI-powered query generation through **Administration → System Settings → AI** and the static `[ai]` provider settings in `config.toml`:

**Settings managed in the Admin Settings UI (seeded from `config.toml` on first boot):**
- **Enabled**: Enable/disable AI features (default: `true`)
- **API Key**: OpenAI API key (marked as sensitive, hidden in UI); used by the `openai` provider
- **Base URL**: OpenAI-compatible API endpoint (default: `https://api.openai.com/v1`); used by the `openai` provider
- **Model**: Model name (default for OpenAI: `"gpt-6-luna"`; a Bedrock model id / inference-profile ARN such as `"anthropic.claude-3-5-sonnet-20241022-v2:0"` for Bedrock)
- **Max Tokens**: Maximum tokens to generate (default: `1024`)
- **Temperature**: Generation temperature `0.0`–`1.0` (default: `0.1`)
- **Reasoning Effort**: `none`, `low`, `medium`, `high`, `xhigh` or `max` for reasoning-capable models (default: empty)

**Static settings read from `config.toml` or environment variables on every start:**
- **Provider** (`ai.provider`): AI transport to use — `openai` (default) or `bedrock`
- **Region** (`ai.region`): AWS region for the `bedrock` provider (e.g. `us-east-1`); required when `provider = "bedrock"`
- **Ask Chef Model** (`ai.ask_chef_model`): Model for Ask Chef; empty disables it

**Supported Providers:**
- **OpenAI** (`provider = "openai"`): Use default base URL (https://api.openai.com/v1)
- **OpenRouter**: OpenAI provider with base URL set to "https://openrouter.ai/api/v1"
- **Azure OpenAI**: OpenAI provider pointed at your Azure endpoint
- **Local Models**: OpenAI provider pointed at your local OpenAI-compatible server
- **AWS Bedrock** (`provider = "bedrock"`): Native Bedrock via the unified Converse API. Works across Claude/Llama/Titan/Nova/Mistral. Authenticates through the standard AWS credential chain (environment, shared config, or an IAM role) — no API key is stored in Logchef.

**Optional `config.toml` seeding (first boot only for UI-managed keys):**

OpenAI (or OpenAI-compatible):
```toml
[ai]
enabled = true  # default: true
provider = "openai"  # static; default when omitted
base_url = "https://api.openai.com/v1"
api_key = ""  # Set via Admin UI after first boot
model = "gpt-6-luna"
max_tokens = 1024
temperature = 0.1
```

OpenAI shuts `gpt-4o` down on its API on 14 January 2027. Upgrading Logchef
moves a stored model of exactly `gpt-4o` to `gpt-6-luna` when the base URL is
OpenAI's API, including a data residency endpoint such as
`https://eu.api.openai.com/v1`. If you use another `gpt-4o` snapshot, such as
`gpt-4o-mini`, or reach OpenAI's `gpt-4o` through a proxy, change the model in
the AI tab of **Administration → System Settings** before then. Also remove
`model = "gpt-4o"` from `config.toml`, `LOGCHEF_AI__MODEL` and Helm values: a
new install stores it at first boot. `ask_chef_model` is read from config on
every start, so change a `gpt-4o` there too.

AWS Bedrock (credentials via the AWS chain / IAM role, no api_key):
```toml
[ai]
enabled = true
provider = "bedrock"
region = "us-east-1"
model = "anthropic.claude-3-5-sonnet-20241022-v2:0"
max_tokens = 1024
temperature = 0.1
```

Reasoning-capable models (e.g. `gpt-6-luna` on OpenAI, `openai.gpt-5.6-*` on
Bedrock) accept an optional `reasoning_effort`: `none`, `low`, `medium`, `high`,
`xhigh` or `max`. Reasoning tokens count against `max_tokens`, so raise
`max_tokens` when using a higher effort — otherwise the model can spend its
whole budget thinking and return no query.

The `bedrock` provider sends a set value to any model, and models without
reasoning reject it, so only set it for models that support reasoning. The
`openai` provider sends it only to OpenAI's reasoning models: names starting
with `gpt-5`, `gpt-6`, `o1`, `o3` or `o4`, after any `provider/` prefix such as
OpenRouter's `openai/`. It ignores the value for other models. Any effort other
than `none` drops `temperature` from the request, because OpenAI's reasoning
models do not take it.

Leave `reasoning_effort` empty (or omit it) for the model default. One
exception: with the default model on OpenAI's API (`gpt-6-luna`, with an empty
`base_url`, `https://api.openai.com/v1` or a data residency endpoint such as
`https://eu.api.openai.com/v1`), an empty value sends
`reasoning_effort = "none"`. GPT-6 models reason at `medium` by default, and
`none` keeps SQL generation fast and the `temperature` in effect. For any other
reasoning model, such as `gpt-6-sol`, set `reasoning_effort` yourself: its
default effort is not `none`, so it may reject `temperature`.

OpenAI with reasoning:
```toml
[ai]
enabled = true
provider = "openai"
model = "gpt-6-luna"
reasoning_effort = "medium"
max_tokens = 4096
```

Bedrock with reasoning:
```toml
[ai]
enabled = true
provider = "bedrock"
region = "ap-south-1"
model = "in.openai.gpt-5.6-luna"
reasoning_effort = "high"
max_tokens = 4096
```

**Ask Chef.** Ask Chef is the read-only investigation assistant in the Explorer.
It runs on the Bedrock provider or on any OpenAI-compatible endpoint (OpenAI,
OpenRouter, or a local server). It is built for Claude Haiku 5.5, and it needs a
model that supports tool calls. Set `ask_chef_model` to the model. It reuses
`enabled`, `provider` and the provider's credentials above. An empty
`ask_chef_model` disables Ask Chef. Unlike the settings in the Admin UI,
`ask_chef_model` is read from `config.toml` (or `LOGCHEF_AI__ASK_CHEF_MODEL`) on
every start.

Bedrock (a Bedrock model id or inference profile):
```toml
[ai]
enabled = true
provider = "bedrock"
region = "us-east-1"
model = "anthropic.claude-3-5-sonnet-20241022-v2:0"
ask_chef_model = ""  # Bedrock model id for Ask Chef; empty disables it
```

OpenRouter (or another OpenAI-compatible endpoint). Ask Chef needs an API key:
with an empty `api_key` it stays disabled. Do not put the key in `config.toml`;
set `LOGCHEF_AI__API_KEY` in the environment instead.
```toml
[ai]
enabled = true
provider = "openai"
base_url = "https://openrouter.ai/api/v1"
ask_chef_model = "anthropic/claude-haiku-5.5"
```

`api_key` and `base_url` are seeded into the database on first boot, like the
rest of `[ai]`. On an existing install, `LOGCHEF_AI__API_KEY` and `base_url` in
`config.toml` have no effect: set the API key and base URL in the AI tab of
**Administration → System Settings**, then restart Logchef. Ask Chef reads them
at startup.

Ask Chef asks the model for no reasoning (`reasoning_effort = "none"`) and caps
each answer with `max_completion_tokens`. A model or endpoint that rejects either
parameter fails every Ask Chef answer with an error.

**Note:** At startup, stored values in **Administration → System Settings → AI** override `[ai]` keys in `config.toml` and environment variables, falling back to static config for any key not stored in the database. `provider`, `region`, and `ask_chef_model` are static-only and are always read from `config.toml` or environment variables at startup.

### Alerting

Configure delivery and SMTP in **Administration → System Settings → Alerts**.
Create reusable notification destinations and select them in each alert rule.
See [Alerting](/features/alerting/#notification-destinations).

**Settings available:**
- **Enabled**: Enable/disable alert evaluation and delivery (default: `true`)
- **SMTP Host**: Email server hostname
- **SMTP Port**: Email server port
- **SMTP Username**: SMTP auth username (optional)
- **SMTP Password**: SMTP auth password (optional)
- **SMTP From**: From address for alert emails
- **SMTP Reply-To**: Reply-To address (optional)
- **SMTP Security**: `none`, `starttls`, or `tls`
- **Default Lookback**: Default time range for alert queries (e.g., "5m")
- **History Limit**: Number of historical events to keep per alert (default: 50)
- **External URL**: Backend URL for API access
- **Frontend URL**: Frontend URL for web UI links in notifications
- **Request Timeout**: Alert notification request timeout (default: "5s")
- **TLS Insecure Skip Verify**: Skip TLS cert verification (dev only)

**Optional `config.toml` settings for first boot:**
```toml
[alerts]
enabled = true  # default: true
default_lookback = "5m"
history_limit = 50
```

Set SMTP, the frontend URL, and the notification timeout in System Settings.
Enable both `alerts.enabled` and `jobs.enabled` on at least one replica to
evaluate rules and deliver notifications. At startup, a stored
`alerts.enabled` setting takes precedence over the configuration file and
environment.

Webhook, Slack, PagerDuty, and Alertmanager requests reject private, loopback, link-local, CGNAT, unspecified, and IPv6 translation (NAT64 local-use, SIIT, 6to4, Teredo) destination addresses by default. Redirects are not followed. `request_timeout` bounds each webhook, Slack, PagerDuty, Alertmanager, and SMTP request.

Logchef logs failed deliveries with the destination name and stores the error
on the delivery record. For webhook destinations, a refusal records only the
HTTP status code. Slack adds its response error code. PagerDuty adds its
parsed response message and errors, with the routing key masked. For
Alertmanager, the server log and the rule's delivery history record each
failed host with the HTTP status code and standard status text, or the request
error class. Logchef omits the response body for every Alertmanager destination.

To use an internal receiver, add its exact hostname or IP address to the static configuration and restart Logchef:

```toml
[alerts]
webhook_allowed_hosts = ["receiver.example.internal", "127.0.0.1"]
```

`alerts.webhook_allowed_hosts` defaults to `[]`. Entries contain hostnames or IP addresses, without schemes, ports, or wildcards. An entry permits private destinations for that host on any port. A hostname entry skips the address check for every IP it resolves to, so only allow hostnames whose DNS you control. For the local development receiver at `http://localhost:8888`, allow `"localhost"`. This setting stays in the configuration file and is not managed through the Admin UI.

**Note:** After first boot, manage all other alert settings via **Administration → System Settings → Alerts**.

For alert configuration examples, notification setup, and best practices, see the [alerting feature guide](/features/alerting/).

### Scheduled report recipients

A scheduled report goes to Logchef users and teams. Two settings under **Administration → System Settings → Reports** decide whether it may also go to an email address that belongs to no Logchef user:

- **External Recipients** (`reports.external_recipients`, default `false`): when false, no external address receives a report.
- **Allowed Email Domains** (`reports.allowed_email_domains`, default empty): domains separated by commas, such as `example.com, partner.example`. An external address must be in one of them exactly; a subdomain does not match. `*` allows every domain. With external recipients on and this list empty, no address passes.

Logchef checks both settings when a report is saved and again at every send, so turning them off stops delivery on the next run; the run history records the address as `skipped` with `external_disabled` or `domain_not_allowed`. An external address receives every panel that the report owner can reach. An address that belongs to a Logchef user, in any letter case, is that user, and receives only the panels the user can reach, whatever these settings say.

Both settings decide where report data may be mailed, so they change only from a browser session, not with an API token, and every change is in the audit log.

## Environment Variables

All configuration options set in the TOML file can be overridden or supplied via environment variables. This is particularly useful for sensitive information like API keys or for containerized deployments.

Environment variables are prefixed with `LOGCHEF_`. For nested keys in the TOML structure, use a double underscore `__` to represent the nesting.

**Format:** `LOGCHEF_SECTION__KEY=value`

**Examples:**

- Set server port:
  ```bash
  export LOGCHEF_SERVER__PORT=8125
  ```
- Set OIDC provider URL:
  ```bash
  export LOGCHEF_OIDC__PROVIDER_URL="http://dex.example.com/dex"
  ```
- Turn off [update checks](#update-checks-and-privacy):
  ```bash
  export LOGCHEF_SERVER__CHECK_UPDATES=false
  ```
- Set admin emails (comma-separated for arrays):
  ```bash
  export LOGCHEF_AUTH__ADMIN_EMAILS="admin@example.com,ops@example.com"
  ```
- Set AI API Key:
  ```bash
  export LOGCHEF_AI__API_KEY="sk-your_actual_api_key_here"
  ```
- Enable AI features and set the model:
  ```bash
  export LOGCHEF_AI__ENABLED=true
  export LOGCHEF_AI__MODEL="gpt-6-luna"
  ```
- Configure alerting:
  ```bash
  export LOGCHEF_ALERTS__ENABLED=true
  export LOGCHEF_JOBS__ENABLED=true
  ```

Environment variables take precedence over values defined in the TOML configuration file.

## Production Configuration

For production deployments, ensure you:

1. Set appropriate `host` and `port` values
2. Configure a secure `client_secret` for OIDC
3. Set the correct `redirect_url` matching your domain
4. Configure admin emails for initial access
5. Adjust session duration based on your security requirements
6. Set logging level to "info" or "warn"
7. If using AI features, ensure `LOGCHEF_AI__API_KEY` is set securely
8. If using alerting, set **Frontend URL** in the **Alerts** settings for links in notifications
9. If sending email, configure SMTP and set **SMTP Security** to `tls` or `starttls`

## Minimal Production Configuration

This example shows the **essential configuration** required to run Logchef. All other settings (AI, alerting, sessions) are managed via the Admin Settings UI.

```toml
[server]
port = 8125
host = "0.0.0.0"
http_server_timeout = "15m"

[sqlite]
path = "/data/logchef.db"

[oidc]
provider_url = "https://dex.example.com"
auth_url = "https://dex.example.com/auth"
token_url = "https://dex.example.com/token"
client_id = "logchef"
client_secret = "your-secure-secret"
redirect_url = "https://logchef.example.com/api/v1/auth/callback"
scopes = ["openid", "email", "profile"]

[auth]
admin_emails = ["admin@example.com"]
api_token_secret = "your-secret-key-minimum-32-characters-long"

```

**After deployment:**
1. Login as admin user
2. Navigate to **Administration → System Settings**
3. Configure:
   - **AI** tab: Enable AI features and add API key
   - **Alerts** tab: Configure SMTP and notification settings
   - **Authentication** tab: Set session duration and limits
   - **Server** tab: Set frontend URL if needed

If your frontend is served from a different origin before first login, set
`LOGCHEF_SERVER__FRONTEND_URL` in the environment to ensure auth redirects return to the UI.

See [`config.toml`](https://github.com/mr-karan/logchef/blob/main/config.toml) for a fully commented configuration example.
