# Logchef Helm chart

The chart deploys Logchef, optional Dex, an optional ClickHouse instance
(`operator` mode via Altinity ClickHouseInstallation by default, or
`standalone` mode as a single-node StatefulSet without CRDs), and an optional
Vector log collector.

The chart runs ClickHouse 26.8.2.7. Logchef's built-in schema needs 26.8 or
later for its text index. An external ClickHouse on an older version works
with tables you create yourself.

## Standalone preset (no Altinity operator, no Dex)

For a zero-CRD self-hosted cluster install using built-in local email+password
auth, a single-node ClickHouse StatefulSet (`default.logs` with the 10-column
OTEL schema and 30-day TTL), declarative provisioning (`Default` team + `Logs`
source), and Vector (OTLP/gRPC `:4317`, OTLP/HTTP `:4318`, JSON HTTP
`:8080/logs`, Syslog TCP/UDP `:5514`):

```sh
kubectl create namespace logchef
kubectl create secret generic logchef-secrets -n logchef \
  --from-literal=api-token-secret="$(openssl rand -hex 32)" \
  --from-literal=admin-password="$(openssl rand -hex 16)" \
  --from-literal=clickhouse-user="logchef" \
  --from-literal=clickhouse-password="$(openssl rand -hex 24)"

helm install logchef deployment/helm -n logchef \
  -f deployment/helm/values-standalone.yaml
```

If you change `clickhouse-user` in `logchef-secrets`, set
`logchef.provisioning.clickhouseUser` to the same username: `provisioning.toml`
resolves only the password from the Secret via `secret_ref`, not the username.

Customize the admin email, retention, or storage class with `--set` or a second
values file:

```sh
helm upgrade --install logchef deployment/helm -n logchef \
  -f deployment/helm/values-standalone.yaml \
  --set 'logchef.config.auth.admin_emails={ops@example.com}' \
  --set logchef.config.auth.local.admin_email=ops@example.com \
  --set clickhouse.ttlDays=14 \
  --set clickhouse.storage.size=100Gi
```

When serving Logchef over plain HTTP (for example via `kubectl port-forward`),
set `--set logchef.config.server.secure_cookie=false` so the browser keeps the
session cookie. Set it back to `true` (the default) behind an HTTPS Ingress or
Gateway.

### Standalone PVC backups and upgrades

- **Logchef metadata PVC** (`<release>-logchef-data`, `/data/local.db`):
  back up with SQLite's online `.backup` command or a VolumeSnapshot while the
  pod is quiescent, and keep `logchef-secrets` (`api-token-secret` invalidates
  all existing API tokens if rotated).
- **ClickHouse data PVC** (`data-<clickhouse-name>-0`, `/var/lib/clickhouse`):
  StatefulSet PVCs are retained across `helm upgrade` and `helm uninstall`.
  Use ClickHouse `BACKUP TABLE default.logs TO ...` or VolumeSnapshots before
  major ClickHouse version bumps.
- **Retention changes:** `clickhouse.ttlDays` applies when `default.logs` is
  first created. On an existing PVC, update retention with
  `ALTER TABLE default.logs MODIFY TTL toDateTime(timestamp) + INTERVAL <days> DAY`.
- **Upgrades:** `helm upgrade logchef deployment/helm -n logchef -f deployment/helm/values-standalone.yaml`.
  The ClickHouse StatefulSet and SQLite Logchef Deployment both preserve their
  PVCs across restarts; ClickHouse restarts in place with one replica.

## Authentication and secrets

Set `logchef.auth.existingSecret` to a persistent Secret containing the
`api-token-secret` key (or set `logchef.auth.apiTokenSecretKey`). The value must
contain at least 32 characters. Manage this Secret outside the chart. Changing
its value invalidates existing API tokens after Logchef loads the new value.

Offline rendering and GitOps must use an existing Secret. For native Helm
installs only, `logchef.auth.generateSecret: true` creates a random Secret on
first install and reuses it through Kubernetes lookup on upgrades. The chart
retains this Secret on uninstall. Offline rendering cannot look up the existing
Secret and generates a different value each time when generation is enabled.

Dex installs no demo login accounts. Configure `dex.connectors`, or explicitly
enable `dex.enablePasswordDB` and supply your own `dex.staticPasswords`. Set
`logchef.oidc.existingSecret` to a Secret with a `client-secret` key; Logchef and
Dex both load the same OIDC client credential from it. Configure your own
`logchef.config.auth.admin_emails`. No default client credential is installed.
For an external identity provider, disable Dex and configure the OIDC provider,
authorization, token, and redirect URLs under `logchef.config.oidc`.

For example, with an external identity provider:

```yaml
logchef:
  auth:
    existingSecret: logchef-api-token
  existingSecret: logchef-config
dex:
  enabled: false
clickhouse:
  enabled: false
```

The configuration Secret must contain a complete `config.toml`. It can also
contain the OIDC credentials. Environment variables in `logchef.extraEnv` can
reference external Secrets when individual credentials need separate storage.

## Configuration and storage

All maps under `logchef.config` become TOML sections. Nested maps, arrays of
tables, booleans, numbers, and strings are preserved. Empty OIDC URLs retain the
chart's computed defaults. Null is not a TOML value; omit optional keys instead.

`logchef.service.port` is the Service's public port. The container and named
probe port use `logchef.config.server.port`, which is the actual listener port.

SQLite Logchef deployments support one replica and default to `Recreate`, so
the old pod stops before a replacement mounts its volume. This causes downtime
during upgrades. Postgres deployments without a single-node PVC default to
`RollingUpdate`. Set `logchef.config.database.driver: postgres` and supply the
connection configuration. For multiple replicas, disable SQLite persistence or
use a ReadWriteMany volume. When using an existing configuration Secret, also
set the chart's database driver to match that file.
`logchef.strategy` can explicitly override the computed strategy.

Dex defaults to SQLite on a persistent volume and uses `Recreate`. Set
`dex.persistence.existingClaim` to reuse a PVC. For multiple replicas or larger
deployments, configure shared `dex.storage` (Postgres, MySQL, or Kubernetes).
External storage does not create or mount a SQLite PVC. `dex.extraEnv` supports
Secret references for storage and connector credentials.

Restricted namespaces must disable `logchef.dataPermsInit.enabled` and configure
pod/container security contexts. The storage driver or preconfigured volume
permissions must make `/data` writable. Dex supports `dex.podSecurityContext`
and `dex.securityContext` too. The bundled ClickHouse templates request extra
capabilities and are not a restricted-profile deployment.

## Update checks

Release builds of Logchef check `https://updates.logchef.app/v1/latest.json`
about once a day and show a newer release on the Admin overview. The request
sends `User-Agent: Logchef/<version>` and nothing else that identifies the
installation. Each replica checks on its own. Logchef needs outbound HTTPS to
that host for the notice. Without it, Logchef runs normally.

To turn checks off, set:

```yaml
logchef:
  config:
    server:
      check_updates: false
```

With `logchef.existingSecret`, set `check_updates = false` under `[server]` in
that Secret's `config.toml`, or add `LOGCHEF_SERVER__CHECK_UPDATES=false` to
`logchef.extraEnv`. Logchef reads the setting at startup.

For what is sent and who sees it, read
[Update checks and privacy](https://logchef.app/getting-started/configuration/#update-checks-and-privacy).

## Upgrade notes

- Set `logchef.auth.existingSecret` to the existing generated Secret's name when
  moving to GitOps. Native Helm upgrades can still reuse a generated Secret
  through lookup without enabling new generation. Preserve its value.
- Demo Dex accounts are removed. Supply connectors or your own static users
  and an OIDC client credential before upgrading. Dex's previous `emptyDir`
  database cannot be preserved after its pod is deleted; the first replacement
  uses a fresh persistent DB.
- ClickHouse names now include the release name by default. **For an existing
  installation, set `clickhouse.name: logchef` before upgrading** to retain its
  ClickHouseInstallation and data. Preserve any existing custom name instead.
- Short Logchef and Dex resource names remain unchanged. Long names reserve
  their suffixes and include a hash. Deployments that relied on truncated long
  names need a planned resource migration.
- The Logchef image is pinned to `v2.3.1`, matching this chart's `appVersion`.
  Set `logchef.image.tag` to retain a newer explicitly chosen image on upgrade.
- Extra pod security fields now take effect. SQLite deployments use a stop/start
  upgrade rather than overlapping pods.

## Checks

Helm 3.19.0 is pinned in CI. It supports the chart's template functions without
requiring Helm 4. The regression suite runs real Helm renders and parses the
generated TOML and YAML.

```sh
helm lint deployment/helm --strict \
  --set logchef.auth.existingSecret=test-api-token --set dex.enabled=false
helm lint deployment/helm --strict -f deployment/helm/values-standalone.yaml
go test ./deployment/helm -v
```

Set `HELM_BIN` if Helm is not on PATH. The Go tests skip when Helm is unavailable;
CI installs Helm and always runs them.
