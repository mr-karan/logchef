---
title: Architecture
head:
  - tag: title
    content: "Logchef Architecture: Log UI over Your Backends | Logchef"
description: "How Logchef works: a single binary that queries ClickHouse, VictoriaLogs and Grafana Loki, with SQLite or Postgres metadata and no ingestion pipeline."
---

## Architectural Overview

Logchef is a specialized query and visualization layer on top of external log storage backends. Its design keeps a clear separation of concerns:

- **Query Engine**: Core focus on transforming user intent into the selected datasource's native query language
- **No Ingestion Pipeline**: The architecture intentionally excludes log collection and focuses only on the query interface
- **Datasource Providers**: Separate providers connect Logchef to ClickHouse, VictoriaLogs, and Grafana Loki.

Logchef reads logs from ClickHouse, VictoriaLogs, or Grafana Loki after your collectors send them there.

## System Overview

![The web UI, CLI, MCP agents, and scripts connect to one Go server. It queries ClickHouse, VictoriaLogs, or Grafana Loki, stores its own records in SQLite or Postgres, and connects to external services for sign-in, notifications, updates, and AI.](./logchef-architecture.svg)

### Technology Stack

#### Backend

- **Go**: Logchef's core backend is written in Go for performance and concurrency
- **SQLite and Postgres**: SQLite is the default metadata store, with Postgres also supported.
- **ClickHouse**: High-performance columnar database optimized for analytical queries on log data
- **VictoriaLogs**: Log-native storage engine accessed via LogsQL and HTTP APIs
- **Grafana Loki**: Log storage that exposes streams via LogQL.

#### Frontend

- **Vue.js**: Modern JavaScript framework used to build the reactive user interface
- **Tailwind CSS**: Utility-first CSS framework for styling the UI components

## Core Components

### 1. Query Engine

- Converts LogchefQL to the selected datasource's native query language
- Manages query execution across multiple sources
- Supports both simple search syntax and datasource-native query modes for complex queries

### 2. Authentication Service

- Integrates with OIDC providers (like Keycloak, Zitadel etc)
- Manages user sessions and authorization
- Enforces role-based access control

### 3. Source Manager

- Manages connections to remote datasource backends
- Handles source registration and validation
- Provides connection pooling mechanisms

## Data Flow

1. **Log Ingestion** (external to Logchef):

   - Collectors such as Vector or Filebeat send logs to ClickHouse, VictoriaLogs, or Grafana Loki.
   - Each collector handles its own schema mapping and transformations

2. **Log Querying** (Logchef's domain):
   - You can search with LogchefQL or write a query in the selected source's native language.
   - Logchef translates LogchefQL into SQL for ClickHouse, LogsQL for VictoriaLogs, or LogQL for Grafana Loki.
   - The datasource provider runs the translated or native query against the selected source.
   - Logchef processes, formats, and displays the results in the UI

## Data Storage

### Metadata Store

Logchef stores application records such as users, teams, queries, alerts, and audit events in SQLite by default or in Postgres.

- **Sources**: Connection details and metadata for remote datasource backends
- **Users**: Account information and authentication data
- **Teams**: Organizational units with role-based access
- **Saved Queries**: Team-specific saved queries with explicit query language and editor mode metadata

### Datasource Backends

Logchef connects to remote datasource backends as sources:

- **ClickHouse sources** can:

  - Use the default OTEL schema as-is
  - Customize the built-in OpenTelemetry (OTEL) schema
  - Use custom schemas

- **VictoriaLogs sources** can:

  - Connect directly to a VictoriaLogs base URL
  - Apply tenant headers and immutable scope filters
  - Use dynamically discovered fields instead of a fixed SQL schema

- **Grafana Loki sources**: Use a stream selector and can send a tenant header.

- **Requirements**:

  - ClickHouse. Creating a table from Logchef's built-in schema needs 26.8 or later, for its text index. Existing tables work on older versions.
  - ClickHouse requires a timestamp field (DateTime/DateTime64)
  - VictoriaLogs defaults to `_time`

- **Schema Agnostic**: Beyond the timestamp field, Logchef works with provider-specific field discovery and schema metadata

## Deployment Considerations

- **Single Binary**: Logchef runs as a lightweight single binary with minimal resource requirements
- **Shared Metadata**: Multiple Logchef replicas can share application records in Postgres.
- **Proxying**: Can be deployed behind reverse proxies like Nginx or Caddy

## Next steps

- See [Database Backends & High Availability](/operations/database-backends/) for running more than one replica
- Review [ClickHouse Schema Design](/integration/schema-design/) for the log table schema Logchef expects
- Check [Teams, Sources & Access Control](/core/user-management/) for how access is scoped

## Choosing a log analytics stack

[Compare Logchef with other log analytics tools](/comparisons/) to understand which responsibilities belong to the storage backend and which belong to the query UI. Use [dashboards](/features/dashboards/) for shared views and the [MCP server](/integration/mcp-server/) for agent investigations.
