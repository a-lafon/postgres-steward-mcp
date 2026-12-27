---
title: "@modelcontextprotocol/server-postgres is deprecated: what to use instead"
description: The reference Postgres MCP server is archived, and its read-only protection can be bypassed with a COMMIT. How to check it, how to switch in one line, and the other servers to consider.
---

# @modelcontextprotocol/<wbr>server-postgres is deprecated: what to use instead

The reference PostgreSQL server of the Model Context Protocol is archived. npm shows this on its page: "Archived and unmaintained; no security guarantees". Its last version, 0.6.2, still installs and still runs, which is why many configurations use it.

## What is wrong with it

It protects your database with one read-only transaction around each call. PostgreSQL accepts several statements in one call, so the SQL can end that transaction and go on without it. We ran this against PostgreSQL 17 on 2026-12-27:

| Statement sent to the tool | server-postgres 0.6.2 | Postgres Steward 1.1.0 |
|---|---|---|
| `DELETE FROM orders` | refused | refused |
| `COMMIT; DROP TABLE orders;` | **the table is gone** | refused |
| 100,000 rows of two columns | 9,088,897 characters sent to the model | 5,507 characters, and a line that says the result was cut |

Datadog Security Labs [described the flaw](https://securitylabs.datadoghq.com/articles/mcp-vulnerability-case-study-SQL-injection-in-the-postgresql-mcp-server/) in August 2025. The agent does not have to be malicious: a text it reads, in a ticket or in a row, can carry the statement. [Other servers had such flaws too](../vulnerabilities/), most of them now fixed.

## Switch in one line

Replace the name of the package in the configuration of your client. The URI can stay where it is:

```json
{
  "mcpServers": {
    "postgres": {
      "command": "npx",
      "args": [
        "-y",
        "postgres-steward-mcp",
        "postgresql://user:password@localhost:5432/mydb"
      ]
    }
  }
}
```

What changes for you:

- The tool `query` becomes `execute_sql`, with the same `sql` parameter. Update the permissions that name it.
- The schema comes from tools, `list_objects` and `get_object_details`, not from MCP resources, and covers every schema, not only `public`.
- Results are CSV, 100 rows by default, not JSON without a limit.
- One call takes one statement.
- Nine more tools come with it: query plans, index tests, slow queries, locks, health.

Then replace the user of the URI by [a role that can only read](../read-only-role/). No server makes up for a superuser.

## The other choices

- **You need a small fix and nothing else.** The fork that Datadog names, `@zeddotdev/postgres-context-server`, closes the flaw.
- **You also use MySQL, SQL Server or SQLite.** [DBHub](https://github.com/bytebase/dbhub) or [MCP Toolbox](https://github.com/googleapis/mcp-toolbox) serve several databases. DBHub can write unless you set `readonly = true`.
- **You want index advice in Python.** [Postgres MCP Pro](https://github.com/crystaldba/postgres-mcp): start it with `--access-mode=restricted`, since it can write by default.

[The full comparison](../compare/)
