---
title: Backup & Upgrades
head:
  - tag: title
    content: "Backup, Retention, and Upgrades for Self-Hosted Logchef | Logchef"
description: "Back up SQLite metadata and single-node ClickHouse logs, adjust ClickHouse TTL after first boot, and upgrade Docker Compose and Helm standalone deployments."
---

This page covers day-2 operations for the single-node [Docker Compose starter](/getting-started/quickstart/) (`deployment/docker/`) and the [Helm standalone preset](/integration/kubernetes/#self-hosting-logchef-on-kubernetes) (`deployment/helm/values-standalone.yaml`). Helm resource names assume the release name `logchef`.

For multi-replica Postgres metadata deployments, see [Database Backends](/operations/database-backends/).

## SQLite metadata backup

Logchef stores users, teams, sources, saved queries, dashboards, alerts, and API token hashes in `/data/local.db`. Always back up your secrets (`.env` in Compose or `logchef-secrets` in Kubernetes) alongside `local.db`: losing `LOGCHEF_API_TOKEN_SECRET` (`api-token-secret`) invalidates all existing API tokens.

### Docker Compose

Stop `logchef` briefly so SQLite flushes its WAL cleanly, then archive the volume:

```bash
docker compose stop logchef
docker run --rm \
  -v "$(docker compose config --format json | jq -r '.volumes."logchef-data".name'):/data:ro" \
  -v "$PWD/backups:/backup" \
  alpine:3.24.2 \
  tar czf "/backup/logchef-meta-$(date -u +%Y%m%dT%H%M%SZ).tar.gz" -C /data .
docker compose start logchef
```

To restore, stop `logchef`, extract the archive back into `/data`, restore `.env`, and run `docker compose up -d logchef`.

### Helm standalone preset

Logchef mounts the `logchef-data` PVC at `/data`. Either:

- Take a CSI `VolumeSnapshot` of `logchef-data` (scale the Deployment to `0` briefly if your storage driver does not quiesce SQLite WAL files), or
- Copy `/data/local.db` while the pod is scaled down or via a one-off pod mounting the PVC, and keep an encrypted copy of the `logchef-secrets` Kubernetes Secret.

## ClickHouse data backup

The starter stores logs in `default.logs` on a single ClickHouse node (`clickhouse-data` volume in Compose, `data-logchef-0` PVC in Helm).

### Logical table backup (online)

ClickHouse supports native online backups to a configured disk or S3 bucket without stopping ingestion:

```sql
BACKUP TABLE default.logs
TO S3('https://s3.example.com/logchef-backups/logs-20261210', '<access_key>', '<secret_key>');
```

Restore with the matching `RESTORE TABLE default.logs FROM ...` statement. See the ClickHouse backup documentation for incremental backups and local `Disk(...)` targets.

### Volume / PVC snapshot

- **Docker Compose:** stop `vector` and `clickhouse` (or flush and freeze parts with `ALTER TABLE default.logs FREEZE`), snapshot or archive the `clickhouse-data` volume, then start both services.
- **Helm standalone preset:** take a CSI `VolumeSnapshot` of `data-logchef-0` before major ClickHouse upgrades. StatefulSet PVCs are retained across `helm upgrade` and `helm uninstall`.

## Changing log retention (TTL) after first boot

`LOGCHEF_TTL_DAYS` (Compose) and `clickhouse.ttlDays` (Helm standalone) are applied when `default.logs` is first created. On an existing volume or PVC, alter the table TTL directly:

### Docker Compose

```bash
source .env
docker compose exec clickhouse clickhouse-client \
  --user "$CLICKHOUSE_USER" --password "$CLICKHOUSE_PASSWORD" \
  --query "ALTER TABLE default.logs MODIFY TTL toDateTime(timestamp) + INTERVAL 14 DAY"
```

Update `LOGCHEF_TTL_DAYS=14` in `.env` and run `docker compose up -d logchef` so the provisioned source's retention metadata matches.

### Helm standalone preset

```bash
kubectl exec -n logchef sts/logchef -- bash -c '
  clickhouse-client --user "$CLICKHOUSE_USER" --password "$CLICKHOUSE_PASSWORD" \
    --query "ALTER TABLE default.logs MODIFY TTL toDateTime(timestamp) + INTERVAL 14 DAY"
'
```

Update `clickhouse.ttlDays` in your values file (or `--set clickhouse.ttlDays=14`) on the next `helm upgrade` so the provisioned source metadata stays aligned.

Because `default.logs` sets `PARTITION BY toDate(timestamp)` and `ttl_only_drop_parts = 1`, ClickHouse drops expired daily partitions as whole directories rather than rewriting parts.

## Upgrading images

Database migrations in Logchef are forward-only — always back up SQLite metadata before upgrading to a new Logchef release, and read the release's upgrade notes in `CHANGELOG.md`.

### Docker Compose

1. **Logchef:** set `LOGCHEF_IMAGE` in `.env` to the target image tag, for example `ghcr.io/mr-karan/logchef:v2.10.0`:

   ```bash
   docker compose pull logchef
   docker compose up -d logchef
   ```

2. **ClickHouse:** keep ClickHouse on `26.8` or later (`default.logs` requires 26.8+ for its `text` index). Back up or snapshot `clickhouse-data`, bump the `clickhouse/clickhouse-server` tag in `docker-compose.yml`, and run:

   ```bash
   docker compose pull clickhouse
   docker compose up -d clickhouse
   ```

   Vector buffers incoming logs to disk (`vector-data`, up to 512 MiB) and retries while ClickHouse restarts.

3. **Vector:** bump the `timberio/vector` tag in `docker-compose.yml`, validate `vector.toml` if jumping minor versions, and run `docker compose pull vector && docker compose up -d vector`.

### Helm standalone preset

Upgrade the release with the same values file:

```bash
helm upgrade logchef deployment/helm -n logchef \
  -f deployment/helm/values-standalone.yaml \
  --set logchef.image.tag=v2.10.0
```

What to expect during rollout:

- **Logchef (SQLite):** uses `strategy: Recreate` so the old pod detaches `logchef-data` before the new pod mounts it, causing a short pause during upgrades.
- **ClickHouse (standalone StatefulSet):** restarts its single pod in place while keeping `data-logchef-0` attached.
- **Vector:** uses `RollingUpdate` with an `emptyDir` buffer by default, or `Recreate` when `vector.persistence.enabled=true` on a `ReadWriteOnce` PVC.

## Next steps

- Review database options when moving beyond one replica: [Database Backends](/operations/database-backends/)
- Terminate TLS and configure subpath routing: [Reverse Proxy](/operations/reverse-proxy/)
- Monitor ingestion and query health: [Metrics Reference](/operations/metrics/)
