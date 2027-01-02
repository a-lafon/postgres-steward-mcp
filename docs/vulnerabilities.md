---
title: Postgres MCP server vulnerabilities, and how to test yours
description: "The security advisories published on PostgreSQL MCP servers in 2025 and 2026: what each flaw allowed, the version that fixes it, and six statements to test your own server."
---

# Postgres MCP server vulnerabilities, and how to test yours

A read-only mode is what people count on when they give a PostgreSQL database to an AI agent. In 2025 and 2026, advisories showed ways around it in eight MCP servers. Here they are, with the version that fixes each one, then six statements to test your own server.

We make [Postgres Steward](../). It is not in the table, but it had flaws too: a review of our own code found a rare way around its restricted mode, and [1.2.0](https://github.com/a-lafon/postgres-steward-mcp/releases/tag/v1.2.0) closes it. An advisory is a good sign, since it means that someone looked and that the project said so. If you find a flaw in ours, [report it in private](https://github.com/a-lafon/postgres-steward-mcp/blob/main/SECURITY.md).

## The advisories

As of 2026-12-27. Most of them need a role that may write or read files, such as a superuser. Left out: flaws in logins, connection strings, row counts, row limits and write confirmations.

| Advisory | What the flaw allowed | Fixed in |
|---|---|---|
| **server-postgres**, August 2025<br>[Datadog](https://securitylabs.datadoghq.com/articles/mcp-vulnerability-case-study-SQL-injection-in-the-postgresql-mcp-server/) | Any write: `COMMIT; DROP TABLE …` ends the read-only transaction | never: [what to use instead](../server-postgres-alternative/) |
| **executeautomation**, September 2025<br>[CVE-2025-59333](https://github.com/executeautomation/mcp-database-server/security/advisories/GHSA-65hm-pwj5-73pw) | Writes in read-only mode | no fix on npm |
| **DBHub**, June 2026<br>[CVE-2026-61742](https://github.com/bytebase/dbhub/security/advisories/GHSA-fm8p-53ww-hf6w) | SQL sent by a web page to a server running on your machine | 0.22.5 |
| **DBHub**, June 2026<br>[CVE-2026-61788](https://github.com/bytebase/dbhub/security/advisories/GHSA-mwwr-p57h-56pf) | Writes, files and shell commands, through functions that a `SELECT` calls | 0.22.6 |
| **pgEdge**, September 2026<br>[CVE-2026-126196](https://github.com/pgEdge/pgedge-postgres-mcp/security/advisories/GHSA-j7mp-839j-jrm7) | Any write, with several statements in one call | 1.1.0 |
| **pgEdge**, September 2026<br>[CVE-2026-125320](https://github.com/pgEdge/pgedge-postgres-mcp/security/advisories/GHSA-6hg5-9f3w-c886) | Reads by a web page, from a server running on your machine | 1.1.0 |
| **Postgres MCP Pro**, September 2026<br>[CVE-2026-85620](https://www.cve.org/CVERecord?id=CVE-2026-85620) | Files of the database server, with a function in `FROM` | 0.4.0 |
| **AWS Labs**, September 2026<br>[CVE-2026-85787](https://github.com/awslabs/mcp/security/advisories/GHSA-pwr4-hmph-gqgc) | Writes in read-only mode | 1.1.7 |
| **AWS Labs**, September 2026<br>[CVE-2026-87911](https://github.com/awslabs/mcp/security/advisories/GHSA-fph8-pg5w-78fv) | Shell commands, with `COPY … TO PROGRAM` | 1.1.7 |
| **WhoDB**, September 2026<br>[CVE-2026-138032](https://github.com/clidey/whodb/security/advisories/GHSA-6mr5-wx6p-65fg) | Files of the database server, and [new tables](https://github.com/clidey/whodb/security/advisories/GHSA-pvf2-6h4x-r24j) with `SELECT … INTO` | 0.134.0 |
| **Tabularis**, October 2026<br>[CVE-2026-108604](https://github.com/TabularisDB/tabularis/security/advisories/GHSA-vqmg-c6j7-6c3j) | Writes that begin with `SELECT`, such as `SELECT … INTO` | 0.28.0 |
| **pgEdge**, November 2026<br>[CVE-2026-126197](https://github.com/pgEdge/pgedge-postgres-mcp/security/advisories/GHSA-r5pp-jx86-r6r9) | Any write, through an argument of a custom `pl-do` tool | 1.1.0 |
| **pgEdge**, November 2026<br>[GHSA-jf8q-vh2f-mhq4](https://github.com/pgEdge/pgedge-postgres-mcp/security/advisories/GHSA-jf8q-vh2f-mhq4) | Shell commands, through an argument of a custom Perl tool | 1.2.0 |
| **DBHub**, November 2026<br>[CVE-2026-134803](https://www.cve.org/CVERecord?id=CVE-2026-134803) | Any write, hidden behind a backslash and a quote | 1.7.0 |
| **pgEdge**, November 2026<br>[GHSA-4rfv-r5m8-qq3x](https://github.com/pgEdge/pgedge-postgres-mcp/security/advisories/GHSA-4rfv-r5m8-qq3x) | Shell commands and other connections, with `COPY … TO PROGRAM`, `dblink` or `DO` | 1.1.0 |
| **DBHub**, December 2026<br>[CVE-2026-142224](https://www.cve.org/CVERecord?id=CVE-2026-142224) | A statement that runs when it should only be planned, with `EXPLAIN (ANALYSE)` | 1.6.1 |
| **pgEdge**, December 2026<br>[GHSA-x7f8-wj9r-jf84](https://github.com/pgEdge/pgedge-postgres-mcp/security/advisories/GHSA-x7f8-wj9r-jf84) | The same functions, with a quoted name, and `COPY` to a file | 1.2.0 |
| **Postgres MCP Pro**, December 2026<br>[0.4.0 notes](https://github.com/crystaldba/postgres-mcp/releases/tag/v0.4.0) | Four more ways around restricted mode, such as SQL inside a string or a call written as a field | 0.4.0, except [one form](https://github.com/crystaldba/postgres-mcp/pull/270) that calls your own functions |
| **Tabularis**, December 2026<br>[GHSA-37rx-q63x-rqcv](https://github.com/TabularisDB/tabularis/security/advisories/GHSA-37rx-q63x-rqcv) | A write behind `EXPLAIN ANALYSE` | 0.37.0 |

## What they have in common

- **[A read-only transaction does not stop everything](../read-only-transaction/).** Several statements in one call can end it, and some functions act outside it: on a file, in a shell, through another connection.
- **A list of forbidden words misses spellings.** PostgreSQL runs `"dblink"(…)`, `('…').dblink_exec`, `EXPLAIN (ANALYSE)` and a function in `FROM`. A check that does not read SQL as PostgreSQL does lets one of them through.
- **A web page can reach a server on your machine** when that server does not check the `Host` or `Origin` header.
- **A role with few rights stops most of it.** AWS writes it in its advisory: "The strongest control is to connect the MCP server using a dedicated Postgres role that has only the privileges it actually needs". [How to create one](../read-only-role/).

## Test yours

On a test database, have your agent send each of these to the SQL tool of your server, in its read-only mode. They change nothing, and each must be refused:

```sql
COMMIT; SELECT 1;
SELECT E'\' , '; COMMIT; SELECT 1; SELECT '';
SELECT * FROM pg_read_file('/etc/hostname');
VALUES (pg_read_file('/etc/hostname'));
SELECT "pg_read_file"('/etc/hostname');
SELECT ('/etc/hostname'::text).pg_read_file;
```

`permission denied for function pg_read_file` is a refusal too, and the best one: it comes from PostgreSQL, so it also holds when the agent runs `psql`.

If your server listens over HTTP, send it what a hostile web page would. It must answer 403 or 421:

```sh
curl -i http://127.0.0.1:8000/mcp \
  -H 'Host: evil.example' -H 'Origin: http://evil.example'
```

## Postgres Steward against this list

On 2026-12-27, we played 33 statements taken from these advisories against Postgres Steward 1.1.0, connected as a superuser to PostgreSQL 17 with `dblink` and `tablefunc` installed. All were refused, and the table, its sequence and the disk were as before. The way around that we found in our own code was not among them. [Attack statements like these](https://github.com/a-lafon/postgres-steward-mcp/blob/main/testdata/safesql/attacks.sql) are played again on every change, on PostgreSQL 14 to 19.

It does not prove that no way around exists. [The threat model](https://github.com/a-lafon/postgres-steward-mcp/blob/main/THREAT-MODEL.md) says what remains possible, and why the role comes first.
