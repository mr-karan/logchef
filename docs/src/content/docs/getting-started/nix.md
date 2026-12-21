---
title: Nix and NixOS
head:
  - tag: title
    content: "Install Logchef with Nix and NixOS | Logchef"
description: Run the Logchef server and CLI from the Nix flake, and deploy Logchef on NixOS with the services.logchef module.
---

The Logchef repository is a Nix flake. It builds the server and the CLI from source, and ships a NixOS module that runs the server as a hardened systemd service.

| Output | What it is |
| --- | --- |
| `packages.<system>.logchef` | The server, with the web UI embedded. Also `packages.<system>.default`. |
| `packages.<system>.logchef-cli` | The `logchef` CLI, with bash, zsh and fish completions. |
| `nixosModules.default` | The `services.logchef` NixOS module. |
| `overlays.default` | Adds `logchef` and `logchef-cli` to `pkgs`. |

The flake supports `x86_64-linux`, `aarch64-linux` and `aarch64-darwin`. CI builds both packages on all three, and boots the module in a NixOS VM test on every change to the Nix files or lockfiles.

## Try the CLI

```bash
nix run github:mr-karan/logchef#logchef-cli -- --help
```

Install it into your profile:

```bash
nix profile install github:mr-karan/logchef#logchef-cli
```

Then follow [the CLI setup](/integration/cli/) to sign in to your server.

## Run the server once

To try the server against an existing ClickHouse, VictoriaLogs or Loki backend without installing anything:

```bash
export LOGCHEF_AUTH__API_TOKEN_SECRET="$(openssl rand -hex 32)"
export LOGCHEF_AUTH__ADMIN_EMAILS="admin@example.com"
export LOGCHEF_AUTH__LOCAL__ENABLED=true
export LOGCHEF_AUTH__LOCAL__ADMIN_EMAIL="admin@example.com"
export LOGCHEF_AUTH__LOCAL__ADMIN_PASSWORD="$(openssl rand -hex 16)"
export LOGCHEF_SERVER__SECURE_COOKIE=false

nix run github:mr-karan/logchef
```

Logchef listens on `http://localhost:8125` and keeps its metadata in `local.db` in the current directory.

## Deploy on NixOS

Add the flake as an input and import the module:

```nix
# flake.nix
{
  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-26.11";
    logchef.url = "github:mr-karan/logchef";
  };

  outputs = { nixpkgs, logchef, ... }: {
    nixosConfigurations.logs = nixpkgs.lib.nixosSystem {
      system = "x86_64-linux";
      modules = [
        logchef.nixosModules.default
        ./logchef.nix
      ];
    };
  };
}
```

Leave out `inputs.nixpkgs.follows` for the `logchef` input. The package builds with the Go and Bun versions pinned in Logchef's `flake.lock`, and the fixed-output hashes match only those. Following your own nixpkgs can fail on an older Go, or on a Bun that lays out `node_modules` differently, and it misses the binary cache. The module itself works on any recent NixOS release.

Then configure the service:

```nix
# logchef.nix
{
  services.logchef = {
    enable = true;
    settings = {
      server.public_url = "https://logs.example.com";
      auth.admin_emails = [ "admin@example.com" ];
      auth.local = {
        enabled = true;
        admin_email = "admin@example.com";
      };
    };
    credentialFiles = {
      LOGCHEF_AUTH__API_TOKEN_SECRET = "/run/secrets/logchef-api-token-secret";
      LOGCHEF_AUTH__LOCAL__ADMIN_PASSWORD = "/run/secrets/logchef-admin-password";
    };
  };
}
```

`settings` takes every key from [Configuration](/getting-started/configuration/) and writes them to a TOML file. The module runs `logchef -config` with that file.

### Secrets

The generated config file lands in the Nix store, which every user on the machine can read. Secrets go in as `LOGCHEF_*` environment variables instead: double underscores mark nesting, and a variable overrides the same key in `settings`. The module gives you two ways to set them:

- `credentialFiles` maps a variable to a file that holds only its value. systemd loads each file with `LoadCredential`, so it can stay readable by root only.
- `environmentFile` is one file of `VAR=value` lines, read by systemd.

Both work with any secret manager that writes files at activation, such as [agenix](https://github.com/ryantm/agenix) or [sops-nix](https://github.com/Mic92/sops-nix). Neither may point into the Nix store.

The module refuses to build when `settings` holds a secret, so one can't leak into the store by mistake. It checks for a non-empty `api_token_secret`, `admin_password`, `client_secret`, `api_key`, `provisioning_token`, `password` or `token` at any depth, provisioned sources included, and for a `postgres.dsn` that carries a password. For a provisioned source, name the variable with `secret_ref`.

| Variable | Setting |
| --- | --- |
| `LOGCHEF_AUTH__API_TOKEN_SECRET` | `auth.api_token_secret`. Required, at least 32 characters. |
| `LOGCHEF_AUTH__LOCAL__ADMIN_PASSWORD` | `auth.local.admin_password` |
| `LOGCHEF_OIDC__CLIENT_SECRET` | `oidc.client_secret` |
| `LOGCHEF_POSTGRES__DSN` | `postgres.dsn`, when it carries a password |

### Module options

| Option | Default | Description |
| --- | --- | --- |
| `enable` | `false` | Run Logchef. |
| `package` | the flake's `logchef` | The server package. |
| `settings` | `{ }` | The config file, as Nix. |
| `settings.server.host` | `"127.0.0.1"` | Listen address. Put a reverse proxy in front, or set `"0.0.0.0"`. |
| `settings.server.port` | `8125` | Listen port. |
| `settings.server.check_updates` | `false` | The daily update check. Off, because Nix manages the version. |
| `settings.database.driver` | `"sqlite"` | `"sqlite"` or `"postgres"`. |
| `settings.sqlite.path` | `"/var/lib/logchef/logchef.db"` | The SQLite database. |
| `credentialFiles` | `{ }` | `LOGCHEF_*` variables read from files with `LoadCredential`. |
| `environmentFile` | `null` | A file of `LOGCHEF_*` variables for secrets. |
| `openFirewall` | `false` | Open `settings.server.port`. |

The service runs as a dynamic user with its state in `/var/lib/logchef`, a read-only system, no home directory and no capabilities (`CAP_NET_BIND_SERVICE` only when the port is below 1024). It starts after `postgresql.service`, `clickhouse.service`, `victorialogs.service` and `loki.service` when those services run on the same machine. Two consequences of the sandbox:

- A `settings.sqlite.path` outside `/var/lib/logchef` needs `systemd.services.logchef.serviceConfig.ReadWritePaths`.
- AI query generation through AWS Bedrock can't read `~/.aws`. Pass `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` with `credentialFiles`, or use an instance role.

### Provision teams and sources

Declare teams and sources under `settings.provisioning`, and name the variables that hold their credentials with `secret_ref`. See [Provisioning](/getting-started/provisioning/) for every field.

```nix
services.logchef.settings.provisioning = {
  manage_sources = true;
  manage_teams = true;
  sources = [
    {
      name = "app-logs";
      source_type = "clickhouse";
      meta_ts_field = "timestamp";
      secret_ref = "LOGCHEF_CH_PASSWORD";
      connection = {
        host = "127.0.0.1:9000";
        username = "logchef";
        database = "default";
        table_name = "logs";
      };
    }
  ];
  teams = [
    {
      name = "Platform";
      members = [
        { email = "admin@example.com"; role = "admin"; }
      ];
      sources = [ "app-logs" ];
    }
  ];
};
```

Set `LOGCHEF_CH_PASSWORD` with `credentialFiles` or the `environmentFile`.

### Behind nginx

```nix
services.nginx.virtualHosts."logs.example.com" = {
  enableACME = true;
  forceSSL = true;
  locations."/" = {
    proxyPass = "http://127.0.0.1:8125";
    proxyWebsockets = true;
    recommendedProxySettings = true;
  };
};
```

Logchef sends secure cookies by default, so serve it over HTTPS. Set `settings.server.public_url` to the address users open. Read [Reverse proxy](/operations/reverse-proxy/) for streaming, timeouts and subpaths.

### Postgres metadata

```nix
services.postgresql = {
  enable = true;
  ensureDatabases = [ "logchef" ];
  ensureUsers = [
    { name = "logchef"; ensureDBOwnership = true; }
  ];
};

services.logchef.settings = {
  database.driver = "postgres";
  postgres.dsn = "postgres:///logchef?host=/run/postgresql&user=logchef";
};
```

The service runs as the user `logchef`, so peer authentication over the socket matches the `logchef` role and needs no password. For a Postgres server on another host, pass a DSN with a password in `environmentFile` as `LOGCHEF_POSTGRES__DSN`. See [Database backends](/operations/database-backends/) for when to choose Postgres.

## Coming from oddship/logchef-nix

[oddship/logchef-nix](https://github.com/oddship/logchef-nix), maintained by [@rhnvrm](https://github.com/rhnvrm), packaged Logchef for NixOS first. This module follows its design: a hardened dynamic user, secrets delivered through systemd credentials, and a refusal to build with secrets in the store. Both keep the SQLite database at `/var/lib/logchef/logchef.db`, so switching keeps your data. Back up `/var/lib/logchef` first all the same.

| logchef-nix | This module |
| --- | --- |
| `listenAddress`, `port` | `settings.server.host`, `settings.server.port` |
| `adminEmails` | `settings.auth.admin_emails` |
| `localAuth.enable`, `localAuth.adminEmail` | `settings.auth.local.enabled`, `settings.auth.local.admin_email` |
| `provisioningFile` | `settings.provisioning.file`, or inline `settings.provisioning` |
| `credentialFiles`, `environmentFile` | The same names |
| `credentialNames`, `provisioningCredentialFile` | Not supported. Use `credentialFiles`, and `secret_ref` in provisioning. |

## Versions and upgrades

A Nix build reports its version as the last release in `CHANGELOG.md` plus `+nix`, for example `2.9.0+nix`. The version has build metadata, so the update check never runs on it, whatever `check_updates` says. The commit stays out of the version, so a new commit rebuilds the server only when it changes the server's source or dependencies.

Pin a release by its tag:

```nix
logchef.url = "github:mr-karan/logchef/v2.9.0";
```

The CLI is released on its own `cli-v*` tags. The CLI package on any revision builds the CLI as of that commit.

Database migrations are forward-only. Back up `/var/lib/logchef` (or your Postgres database) before you move the input to a new release, and read the release's upgrade notes. See [Backup and upgrade](/operations/backup-upgrade/).

## Without flakes

The overlay, the packages and the module are plain files under `nix/`:

```nix
let
  src = builtins.fetchTarball "https://github.com/mr-karan/logchef/archive/main.tar.gz";
in
{
  nixpkgs.overlays = [ (import "${src}/nix/overlay.nix") ];
  imports = [ "${src}/nix/module.nix" ];
  services.logchef.enable = true;
}
```

The same caveat as `follows` applies: your nixpkgs must carry the Go version in `go.mod` and a Bun that matches the hashes. `pkgs.callPackage "${src}/nix/logchef-cli.nix" { }` builds only the CLI, which has no such hashes.

## Develop Logchef with Nix

`nix develop` opens a shell with the Go, Bun, Rust, sqlc and golangci-lint versions CI uses. See [Development setup](/contributing/setup/).
