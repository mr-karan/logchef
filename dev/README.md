# Development environment

A local stack for Logchef: ClickHouse, VictoriaLogs, Loki, Dex (OIDC),
Postgres, Mailpit and a webhook receiver in Docker, with Vector feeding demo
logs. `docker-compose.yml` has the services and ports, and `just --list` has
every recipe.

## Start

You need Docker, `just` and `vector`.

```bash
just dev-setup        # starts the stack, creates the ClickHouse tables, prints the next steps
just run-backend      # terminal 1: creates local.db and provisions the team and sources
just run-frontend     # terminal 2
just dev-ingest-logs  # terminal 3: demo logs into all three backends for 60 seconds
```

Open http://localhost:5173 and sign in as `admin@logchef.internal` with the
password `password`. `demo@logchef.internal` is a plain member. The backend
listens on :8125 and reads `dev/config.toml`.

`just dev-seed` adds the user `dev@localhost` with an API token for CLI and
API tests. Run it after the backend has created `local.db`.

## Things the recipes do not tell you

- **Loki needs a tenant header.** `auth_enabled` is on and the sample data
  uses the tenant `dev`, so a direct request needs `X-Scope-OrgID: dev` or it
  gets 401. Loki takes about 20 seconds to become ready.
- **VictoriaLogs is trimmed.** The stack runs only the server on :9428. It
  leaves out `vmauth`, Grafana, `vmalert` and VMUI from the
  [upstream compose files](https://github.com/VictoriaMetrics/VictoriaLogs/tree/master/deployment/docker).
  Use those when you need VMUI.
- **Email goes to Mailpit.** To test delivery, set the SMTP host to `mailpit`
  and the port to `1025`, and read the mail at http://localhost:8025.
- **Webhooks.** Point an alert at the receiver on :8888 and read what it got
  with `just dev-webhook-logs`.
- **Reset.** `just dev-reset` clears the log data and `local.db`. Start the
  backend again before you seed or ingest.
- **Direct ingestion without Vector.** `./ingest-victorialogs.sh` and
  `./ingest-loki.sh` send a small sample to one backend.

## Postgres metadata backend

SQLite is the default. The stack also runs Postgres 17 for the other store:

```bash
LOGCHEF_DATABASE__DRIVER=postgres \
LOGCHEF_POSTGRES__DSN='postgres://logchef:logchef@localhost:5432/logchef?sslmode=disable' \
  just run-backend

docker exec -it dev-postgres-1 psql -U logchef -d logchef
```

## Tests against the stack

- `dev/e2e/` drives the UI in a browser and doubles as a SQLite and Postgres
  parity check.
- `dev/smoke_api.py` checks the API.
- `dev/gallery/` builds the dashboards and screenshots of the docs gallery.
