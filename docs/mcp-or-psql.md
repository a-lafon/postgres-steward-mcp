---
title: "Postgres MCP server or psql: which one for Claude Code?"
description: Claude Code and Codex can already run psql. What an MCP server adds, what it does not protect, and when psql is enough.
permalink: /mcp-or-psql/
---

# Postgres MCP server or psql: which one for Claude Code?

Claude Code and Codex have a shell, so they can already run `psql`. Is an MCP server worth it? For a development database, often not. For a database that matters, yes, for four reasons.

## What an MCP server adds

- **A permission you can give.** Allow `psql` in Claude Code and you allow any SQL, `DROP` included. Allow the `execute_sql` tool of a read-only server and you allow reads. The agent stops asking for each `SELECT`, and you do not have to read each command.
- **Results of a known size.** `psql` prints every row. [Postgres Steward](../) stops at 100 by default and says so, so the agent narrows its query and does not read a table.
- **Tools that are tedious to write in SQL.** Test an index without creating it, find the session at the root of a chain of locks, rank the queries that cost the most. An agent can write that SQL. It has to get it right every time.
- **Texts of queries without their values.** `pg_stat_statements` and `pg_stat_activity` can show the emails and names that your application queries. Postgres Steward erases them before the model reads them.

## What it does not protect

An agent that has a shell can read the URI in the configuration of the MCP server and run `psql` with it. The checks of the server are then out of the way. Only the PostgreSQL role holds in both cases, so do that part first: [a role that can only read](../read-only-role/).

## When `psql` is enough

- The database is a copy on your machine, and you can create it again.
- You want one query, once.
- The agent must write: a migration, a test data set.

Create the role anyway. `psql` with a role that can only read is safer than any MCP server with a superuser.

## And skills?

A skill is a text that tells the agent how to work: what to look at first, what to conclude. It has no access to the database of its own. An MCP server gives the access. They go together: Postgres Steward comes with [four skills](../postgres-skills/), for a slow query, an index audit, an incident and the review of a migration.

[Connect Claude Code](../claude-code/) or [Codex](../codex/), or [compare the servers](../compare/).
