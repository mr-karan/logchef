---
title: Development Setup
head:
  - tag: title
    content: "Local Development Setup | Logchef"
description: "Set up a local Logchef development environment with Go, Bun, and Docker. Run the backend and frontend, then test your changes before contributing."
---

This guide covers multiple ways to set up your Logchef development environment.

## Prerequisites

Logchef requires:
- **Go 1.27+** - Backend development
- **Bun 1.4.4** - Frontend and docs package manager (the version CI uses)
- **Rust 1.93+** - CLI development (optional, only if working on CLI; required by `tailspin` in `cli/Cargo.lock`)
- **Docker** - For running ClickHouse, VictoriaLogs, Loki, Postgres, and Dex
- **just** - Command runner for development tasks
- **sqlc v1.31.1** - SQL code generation
- **golangci-lint v2.15.0** - Go linting. `just lint` fails if your version differs
  from the one pinned in `.github/workflows/go-tests.yml`.

## Installation

Install dependencies using your system's package manager (or the methods below).

### Go Installation

Download Go 1.27 or newer from [go.dev/dl](https://go.dev/dl/), or use your
package manager (for example `brew install go`).

### Bun

Install Bun with your package manager (for example `brew install oven-sh/bun/bun`),
or follow [bun.sh/docs/installation](https://bun.sh/docs/installation). The
frontend lockfile is `frontend/bun.lock`; do not use npm, pnpm, or yarn.

### Additional Tools

```bash
# just - command runner
cargo install just

# sqlc - SQL code generator (pin the version CI uses)
go install github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1

# golangci-lint - install the pinned release binary, for example:
brew install golangci-lint
golangci-lint version   # must print 2.15.0

# Docker - follow official docs for your OS
# https://docs.docker.com/engine/install/
```

## Initial setup

After installing dependencies:

### 1. Generate database code

```bash
# Generate sqlc code from SQL queries
just sqlc-generate
```

### 2. Start development infrastructure

```bash
# One-shot setup: starts Docker infra and initializes ClickHouse tables
just dev-setup

# Or start Docker services only (foreground)
just dev-docker
```

This starts:
- ClickHouse on port 9000 (HTTP: 8123)
- VictoriaLogs on port 9428
- Grafana Loki on port 3100
- Dex OIDC provider on port 5556
- Postgres 17 on port 5432
- Mailpit (UI: 8025, SMTP: 1025) and a test webhook receiver (8888)

### 3. Build the application

```bash
# Build backend + frontend
just build

# Or build separately (build the UI first so Go embeds the latest assets)
just build-ui
just build-backend
```

### 4. Run Logchef

```bash
# Run with the development config (dev/config.toml is the default)
just run

# Or run backend/frontend separately
just run-backend
just run-frontend  # In another terminal
```

Access Logchef at `http://localhost:8125`

## Development Workflow

### Common Commands

```bash
# Run all checks (format, vet, lint, sqlc, tests)
just check

# Run tests with coverage
just test

# Run tests without coverage (faster)
just test-short

# Format code
just fmt

# Lint code
just lint

# Vet code
just vet
```

### Working with database changes

Metadata schema changes apply to both the SQLite and Postgres stores:

1. Add a numbered migration pair in `internal/store/sqlite/migrations/` and `internal/store/postgres/migrations/` (both stores are versioned independently; treat migrations as forward-only)
2. Update queries in `internal/store/sqlite/queries.sql` and `internal/store/postgres/queries.sql`
3. Regenerate code:
   ```bash
   just sqlc-generate
   ```
4. Update models in `pkg/models/` if needed

### Frontend Development

```bash
cd frontend/

# Development server with hot reload
bun run dev

# Type checking
bun run typecheck

# Unit tests
bun run test

# Build for production
bun run build
```

### CLI Development

The CLI is written in Rust and lives in the `cli/` directory:

```bash
# Build debug version (fast compilation)
just build-cli-debug

# Build release version (optimized)
just build-cli

# Run tests
just test-cli

# Lint with clippy
just lint-cli

# Format code
just fmt-cli

# Run all CLI checks
just check-cli
```

The debug binary is at `cli/target/debug/logchef`, release at `cli/target/release/logchef`.

### Docker Development

```bash
# Build Docker image (tags mr-karan/logchef:latest)
just build-docker

# Run the self-hosted starter with your local image (fill secrets in .env first)
cd deployment/docker
cp .env.example .env
LOGCHEF_IMAGE=mr-karan/logchef:latest docker compose up -d
```

For the legacy Dex + synthetic syslog evaluation demo, use `deployment/demo/docker-compose.yml`. For local Go/frontend development against ClickHouse, VictoriaLogs, Loki, and Dex, use `just dev-setup` (`dev/docker-compose.yml`).

## Troubleshooting

### SQLC Generation Fails

Ensure sqlc is installed and in your PATH:
```bash
sqlc version
```

### Frontend Build Errors

Reinstall dependencies from the lockfile:
```bash
cd frontend/
bun install --frozen-lockfile
```

### Docker Permission Issues

Add your user to the docker group:
```bash
sudo usermod -aG docker $USER
newgrp docker
```

### Port Already in Use

Check if another process is using the required ports:
```bash
# Backend (8125)
lsof -i :8125

# ClickHouse (9000, 8123)
lsof -i :9000
lsof -i :8123
```

## Next Steps

- Review the [Architecture Overview](/core/architecture/) to understand the codebase
- See [Roadmap](/contributing/roadmap/) for upcoming features
- Read the main [CONTRIBUTING.md](https://github.com/mr-karan/logchef/blob/main/CONTRIBUTING.md) for contribution guidelines
