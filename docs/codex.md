---
title: Connect Codex to PostgreSQL, read-only
description: Add a Postgres MCP server to Codex with one command or in config.toml, through a role that can only read. With the time limit to know about.
---

# Connect Codex to PostgreSQL, read-only

Codex reaches a PostgreSQL database through an MCP server. This page adds [Postgres Steward](../), which reads and does not write. Give it [a role that can only read](../read-only-role/), not the user of your application.

## With one command

```sh
npx -y postgres-steward-mcp setup --client codex
```

It asks for the URI of the database, checks what the role may do, stores the password in `~/.pgpass`, registers the server in Codex and copies four skills into `~/.codex/skills`. Restart Codex.

## By hand

```sh
codex mcp add postgres \
  --env DATABASE_URI=postgres://steward_observer@localhost:5432/app \
  -- npx -y postgres-steward-mcp
```

Or in `~/.codex/config.toml`:

```toml
[mcp_servers.postgres]
command = "npx"
args = ["-y", "postgres-steward-mcp"]
env = { DATABASE_URI = "postgres://steward_observer@localhost:5432/app" }
```

The URI holds no password: the server reads it from `~/.pgpass`, as `psql` does.

Neither brings [the four skills](../postgres-skills/). To add them: `npx skills add a-lafon/postgres-steward-mcp`.

## The time limit

Codex stops waiting for a tool after 60 seconds (`tool_timeout_sec`), and Postgres Steward stops a statement after 30. If you raise the second with `--statement-timeout`, raise the first in the same entry too.

## What to ask

- "Which queries cost the most on this database?"
- "Why is this query slow, and would an index help?"
- "Who is blocking whom right now?"
