---
title: Postgres MCP servers compared
description: Which PostgreSQL MCP server to choose for Claude Code, Codex or Cursor. Postgres Steward, Postgres MCP Pro, pgEdge, DBHub, MCP Toolbox and Microsoft, by what you need.
---

# Postgres MCP servers compared

We make one of them, Postgres Steward, so check what matters to you. Each fact comes from the code or the documentation of the version named in the table, the latest one on 2026-12-27.

## Which one for you

- **One PostgreSQL database that matters, often without a DBA:** Postgres Steward. Read-only by default, a role that reads only the tables you open, and the tools a DBA uses: plans, index tests, slow queries, locks, health.
- **The same tools, in Python:** [Postgres MCP Pro](https://github.com/crystaldba/postgres-mcp) (crystaldba/postgres-mcp). Its index advice and health checks came first. It can write unless you start it with `--access-mode=restricted`.
- **User accounts held by the server, over HTTP:** [pgEdge Postgres MCP](https://github.com/pgEdge/pgedge-postgres-mcp).
- **Several kinds of databases from one server:** [DBHub](https://github.com/bytebase/dbhub), small and general, or [MCP Toolbox for Databases](https://github.com/googleapis/mcp-toolbox) from Google, with many ready-made tools.
- **An agent that must write or load CSV files:** [Microsoft postgres-mcp](https://github.com/microsoft/postgres-mcp), in preview and closed source.
- **Single sign-on, data masking, or a person who approves each write:** none of these. Look at an access gateway in front of the database, such as Bytebase, Teleport or hoop.dev.
- **@modelcontextprotocol/server-postgres:** do not start with it, it is archived. [What to use instead](../server-postgres-alternative/).

## Side by side

| | Postgres Steward 1.1.0 | Postgres MCP Pro 0.4.0 | pgEdge 1.2.0 | DBHub 2.8.0 | MCP Toolbox 1.21.0 |
|---|---|---|---|---|---|
| Databases | PostgreSQL | PostgreSQL | PostgreSQL | many | many |
| Read-only by default | yes | no | yes | no | no option |
| Prints a role with few rights | yes | no | no | no | no |
| Checks what its role may do | yes | no | no | no | no |
| Limits the size of results | yes, by default | no | 100 rows by default | optional | no |
| Tests an index without creating it | yes | yes | no | no | no |
| Recommends indexes | yes | yes | no | no | no |
| Slow queries | yes | yes | no | no | yes |
| Who blocks whom | yes | no | no | no | yes |
| Tools by default | 10 | 9 | 7 | 2 | 29 |
| License | MIT | MIT | PostgreSQL | MIT | Apache-2.0 |

"No" means that a search of the code and the documentation found nothing. The [longer table](https://github.com/a-lafon/postgres-steward-mcp#how-it-compares-with-other-postgres-mcp-servers) says how each one does it. Something is wrong or out of date? [Tell us](https://github.com/a-lafon/postgres-steward-mcp/issues).

## Three questions to ask of any of them

1. **What can its role do in PostgreSQL?** That is what holds when the agent has a shell and goes around the server. [How to create a role that can only read](../read-only-role/).
2. **Is "read-only" a transaction, or a check of the statement too?** A transaction alone can be ended by a `COMMIT` in the SQL when the server accepts several statements in one call. [The flaws published so far, and how to test yours](../vulnerabilities/).
3. **What happens with a million rows?** Without a limit, they go to the model, and you pay for them.
