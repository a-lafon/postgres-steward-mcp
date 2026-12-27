---
title: Connect Claude Code to PostgreSQL, read-only
description: Give Claude Code access to a Postgres database with an MCP server, a plugin or one command, through a role that can only read. With four skills for slow queries, indexes, incidents and migrations.
---

# Connect Claude Code to PostgreSQL, read-only

Claude Code reaches a PostgreSQL database through an MCP server. This page installs [Postgres Steward](../), which reads and does not write, in three ways: pick one.

## Before you start: a role that can only read

Do not give Claude Code the user of your application: [five questions to settle first](../claude-code-production-database/). Create a role for it, which takes a minute:

```sh
# opens one table; repeat --table for more
npx -y postgres-steward-mcp role --table public.orders > role.sql
psql -v ON_ERROR_STOP=1 -d app -f role.sql
psql -d app -c '\password steward_observer'
```

Without `--table`, the role reads no table at all, and still sees the schema, the slow queries, the locks and the health of the database. [Why the role matters](../read-only-role/). On Supabase, [a few lines differ](../supabase-read-only/).

## 1. One command

```sh
npx -y postgres-steward-mcp setup
```

It asks for the URI of the database, checks what the role may do, stores the password in `~/.pgpass`, registers the server in Claude Code and installs the skills. Restart Claude Code.

## 2. A plugin

In Claude Code:

```
/plugin install postgres-steward --marketplace a-lafon/postgres-steward-mcp
```

It asks for the URI and stores it as a secret, not in `settings.json`. The skills come with it. It does not check the role as `setup` does.

## 3. By hand

```sh
claude mcp add postgres \
  --env DATABASE_URI=postgres://steward_observer@localhost:5432/app \
  -- npx -y postgres-steward-mcp
```

For a team, put the server in the `.mcp.json` of the repository. Each person sets `DATABASE_URI` on their machine, so that no password is committed:

```json
{
  "mcpServers": {
    "postgres": {
      "command": "npx",
      "args": ["-y", "postgres-steward-mcp"],
      "env": { "DATABASE_URI": "${DATABASE_URI}" }
    }
  }
}
```

`claude mcp list` says whether the server starts.

This entry does not bring [the four skills](../postgres-skills/). To add them:

```sh
npx skills add a-lafon/postgres-steward-mcp
```

## What to ask

- "Which queries cost the most on this database?"
- "Find the slowest queries and suggest safe index improvements": [step by step](../find-slow-queries/)
- "Production is slow right now: who is blocking whom?"
- "Is this migration safe to run in production?", with the file: [what each statement stops](../postgres-migration-locks/)

The last three each start a skill: `pg-index-audit`, `pg-incident` and `pg-migration-review`. The fourth, `pg-slow-query`, works on one query you give it.

## When something fails

| What you see | Why, and what to do |
|---|---|
| `permission denied for table …` (42501) | The role may not read this table. The answer gives the `GRANT` that opens it; run it only if its rows may go to the model provider |
| No slow queries | The extension `pg_stat_statements` is missing, or is not in `shared_preload_libraries` |
| No hypothetical index | The extension `hypopg` is missing |
| `connection refused` on `localhost`, with Docker | In a container, `localhost` is the container: use `host.docker.internal` |
| Every tool appears twice | The server is registered twice, by `setup` and by the plugin: keep one |
