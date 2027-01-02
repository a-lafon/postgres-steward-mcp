---
title: Postgres MCP server, read-only by default
description: Open-source PostgreSQL MCP server for Claude Code, Codex, Cursor and Gemini CLI. Find slow queries, test an index, see who blocks whom, on a production database.
---

# The PostgreSQL MCP server you can point at production

Connect Claude Code, Codex, Cursor or any other MCP client to a PostgreSQL database. Your agent explores the schema, runs SQL, reads query plans and finds what makes the database slow. It reads and does not write, and you choose the tables it can read.

```sh
npx -y postgres-steward-mcp setup
```

<img src="https://raw.githubusercontent.com/a-lafon/postgres-steward-mcp/main/assets/demo.gif" width="860" height="659" alt="Three questions to Claude Code during an incident: it finds the idle transaction that blocks an update, is refused a table it may not read, and tests an index that lowers the estimated cost of a query from 310 to 34 without creating it">

## What you can ask

| You ask | What answers |
|---|---|
| Which queries cost the most? | `get_top_queries`, from `pg_stat_statements` |
| Why is this query slow? Would an index help? | `explain_query`, which tests an index without creating it |
| Which indexes does our real traffic need? | `analyze_workload_indexes` |
| Who is blocking whom? | `analyze_locks`, down to the session at the root |
| Is the database healthy? | `analyze_db_health`: indexes, connections, vacuum, sequences, replication, cache |
| What is in this table? | `get_object_details`, then `execute_sql` |

Four [skills](postgres-skills/) chain these tools in the order a DBA would: one slow query, an index audit, an incident, the review of a migration.

## Try it without an agent

```sh
npx -y postgres-steward-mcp check "$DATABASE_URL"
```

`check` prints a first diagnosis in your terminal, without an AI client: what the role can read and write, the health of the database, the three queries that took the most time, and the indexes that would help. On [an example shop](https://github.com/a-lafon/postgres-steward-mcp/blob/main/examples/slow-queries/README.md) with 2 million orders, the last part says:

```
== Indexes that would help
Workload cost 981M → 109389.5 (-100.0%), 1 index, +78 MB, 45 ms
#,cost_change,size,ddl
1,-100.0%,78 MB,"CREATE INDEX ON shop.orders (customer_id, created_at);"
```

The gain is PostgreSQL's estimate. Nothing changes in your database: no index is created. The queries need the `pg_stat_statements` extension and the indexes also need `hypopg`; without them, `check` says what to install.

## Questions

### Is it safe to give an AI agent access to a production PostgreSQL database?

It depends on the PostgreSQL role more than on the MCP server. An agent that has a shell can read the connection URI and run `psql` with it. What the server refuses is then out of the way; what the role may not do still holds.

Postgres Steward works on both. Its `role` command prints the script of a role that has no right to write and reads no table, and you open the tables one by one. The server then takes one read-only statement at a time, in a transaction that is rolled back, with a limit on its duration and on the size of the result. Read [the five questions to settle first](claude-code-production-database/), then create [the read-only role](read-only-role/).

### Can the agent change or delete data?

Not by default. On every change to the project, [a list of attack statements](https://github.com/a-lafon/postgres-steward-mcp/blob/main/testdata/safesql/attacks.sql), from a `DELETE` hidden in a `WITH` to `COMMIT; DROP TABLE`, is played on PostgreSQL 14 to 19, and each one must be refused, even for a superuser. Other servers had [flaws in their read-only mode](vulnerabilities/): their published forms are in that list.

### What is sent to the model provider?

Whatever a tool returns. With a role that reads no table, that is the schema, the statistics and the texts of the queries with their values erased. Some values can still get through, such as a column default: [the list is public](https://github.com/a-lafon/postgres-steward-mcp#what-remains-readable).

### Which clients and which versions of PostgreSQL?

PostgreSQL 14 to 19. `setup` configures [Claude Code](claude-code/), [Codex](codex/), GitHub Copilot CLI and Gemini CLI. [Cursor, VS Code and Claude Desktop](cursor/) take a few lines of JSON.

### What does it cost?

Nothing. It is open source under the MIT license, runs on your machine and needs no account. It talks to your MCP client and to your database, and to nothing else.

## Read next

- [Find slow PostgreSQL queries with Claude Code](find-slow-queries/), step by step
- [Connect Claude Code or Cursor to Supabase, read-only](supabase-read-only/), with a role that reads only the tables you choose
- [Is this PostgreSQL migration safe to run in production?](postgres-migration-locks/) What each statement stops, measured on PostgreSQL 14 to 19
- [PostgreSQL skills for Claude Code, Codex and Cursor](postgres-skills/), with what an agent answers on a blocked database
- [Is it safe to give Claude Code access to a production database?](claude-code-production-database/)
- [Is a read replica enough to protect production from an AI agent?](read-replica/) What it stops and lets through, measured on PostgreSQL 14 to 19
- [Switch from the archived @modelcontextprotocol/server-postgres](server-postgres-alternative/), in one line
- [What a PostgreSQL read-only transaction does not stop](read-only-transaction/): 49 statements, tried on PostgreSQL 14 to 19
- [Postgres MCP servers compared](compare/)
- [The vulnerabilities published on Postgres MCP servers](vulnerabilities/), and six statements to test yours
- [What can your AI agent do to your PostgreSQL database?](ai-agent-postgres-permissions/) One query answers
- [Row-level security can make your AI agent give wrong answers](row-level-security/): measured on three models, and the setting that stops it
- [An MCP server or psql?](mcp-or-psql/)
- [Threat model](https://github.com/a-lafon/postgres-steward-mcp/blob/main/THREAT-MODEL.md): what remains possible when the agent is wrong, or manipulated
