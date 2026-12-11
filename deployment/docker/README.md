# Logchef Self-Hosted Starter (Docker Compose)

Production-ready single-host stack with zero manual UI setup:

- **Logchef** on `:8125` with built-in local auth (`[auth.local]`) and declarative provisioning (`Default` team + `Logs` ClickHouse source).
- **ClickHouse 26.8+** with memory caps (`CLICKHOUSE_MEM_LIMIT`, default `2g`) and an auto-created `default.logs` OpenTelemetry table (`text` body index + configurable TTL, default 30 days).
- **Vector** accepting real logs over OTLP/HTTP (`:4318`), OTLP/gRPC (`:4317`), JSON/NDJSON HTTP (`:8080/logs`), and Syslog TCP+UDP (`:5514`), normalizing everything into `default.logs` with disk buffering and retries.

Requires Docker Compose v2.23.1+ and a host with at least 4 GB RAM.

## Quick Start

```bash
cp .env.example .env
sed -i.bak \
  -e "s|^LOGCHEF_API_TOKEN_SECRET=.*|LOGCHEF_API_TOKEN_SECRET=$(openssl rand -hex 32)|" \
  -e "s|^LOGCHEF_ADMIN_PASSWORD=.*|LOGCHEF_ADMIN_PASSWORD=$(openssl rand -hex 16)|" \
  -e "s|^CLICKHOUSE_PASSWORD=.*|CLICKHOUSE_PASSWORD=$(openssl rand -hex 24)|" \
  .env && rm -f .env.bak

docker compose up -d
```

Open `http://localhost:8125` and sign in with `LOGCHEF_ADMIN_EMAIL` (default `admin@logchef.local`) and `LOGCHEF_ADMIN_PASSWORD` from `.env`.

If you put Logchef behind an HTTPS reverse proxy, set `LOGCHEF_SECURE_COOKIE=true` in `.env` and restart `logchef`.

## Sending Logs

Vector binds ingest ports to `127.0.0.1` by default. Set `VECTOR_BIND_ADDR=0.0.0.0` in `.env` to accept logs from other hosts on a trusted network.

### OTLP/HTTP (`:4318/v1/logs`) & OTLP/gRPC (`:4317`)

Vector's OpenTelemetry source accepts standard OTLP protobuf over HTTP (`Content-Type: application/x-protobuf`, default in OpenTelemetry SDKs) and gRPC. Point any OpenTelemetry SDK or collector at it:

```bash
export OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
export OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318
export OTEL_SERVICE_NAME=checkout-api
# Or gRPC on http://127.0.0.1:4317
```

Nested OTLP resource and log attributes are flattened with `.` separators (arrays are JSON-encoded; scalars are stringified) into `log_attributes`.

### JSON / NDJSON over HTTP (`:8080/logs`)

```bash
curl -sS -X POST http://127.0.0.1:8080/logs \
  -H 'Content-Type: application/json' \
  -d '{"service":"billing","level":"warn","message":"retrying invoice","attempt":2}'
```

### Syslog (TCP or UDP `:5514`)

```bash
printf '<134>1 2026-12-10T12:00:00Z host1 nginx 1234 - - upstream healthy\n' | nc -w1 127.0.0.1 5514
```

## API Tokens

Tokens are never hardcoded. Create one from **Profile → API Tokens** in the UI, or via the API:

```bash
source .env
curl -sf -c /tmp/lc.cookies -X POST http://127.0.0.1:8125/api/v1/auth/local/login \
  -H 'Content-Type: application/json' \
  -d "{\"email\":\"${LOGCHEF_ADMIN_EMAIL}\",\"password\":\"${LOGCHEF_ADMIN_PASSWORD}\"}" >/dev/null
curl -sf -b /tmp/lc.cookies -X POST http://127.0.0.1:8125/api/v1/me/tokens \
  -H 'Origin: http://127.0.0.1:8125' -H 'Content-Type: application/json' \
  -d '{"name":"cli","scopes":["teams:read","sources:read","logs:read"]}' | jq -r '.data.token'
rm -f /tmp/lc.cookies
```

## Retention & Backups

- **Change TTL after first boot:** `LOGCHEF_TTL_DAYS` applies when the table is first created. To change retention on an existing table, run:
  ```bash
  docker compose exec clickhouse clickhouse-client \
    --user "$CLICKHOUSE_USER" --password "$CLICKHOUSE_PASSWORD" \
    --query "ALTER TABLE default.logs MODIFY TTL toDateTime(timestamp) + INTERVAL 14 DAY"
  ```
- **Metadata backup:** Back up `/data/local.db` from the `logchef-data` volume (using SQLite `.backup` or while `logchef` is stopped) alongside `.env` (losing `LOGCHEF_API_TOKEN_SECRET` invalidates existing API tokens).
- **Upgrades:** Bump `LOGCHEF_IMAGE` in `.env` and run `docker compose pull && docker compose up -d`.
