# Threat model

> Suppose the agent is wrong, or manipulated. What can it still do to the database, and what stops it?

This page answers for the default setup: restricted mode, and the role that [`role`](README.md#read-only-role) creates. To report a vulnerability, see [SECURITY.md](SECURITY.md).

**Not trusted:** the SQL the agent writes, and every text it reads, in the database or elsewhere.
**Trusted:** PostgreSQL, the DBA who runs the script of `role`, and the person who starts the server and chooses its flags.

## 1. The agent is wrong

It writes a bad query, repeats it in a loop, or runs a `DROP` that it believes useful.

| What stops it | Held by |
|---|---|
| Writes: the role is granted no write privilege on any table | PostgreSQL |
| Writes: restricted mode refuses the statement, and the transaction is read-only and rolled back | the server |
| Load: 5 connections at most | PostgreSQL and the server |
| Load: 30 s per statement, 10 s waiting for a lock | the server |
| Disk: a query stops when a process has written 1 GB of temporary files, if the administrator may set [`temp_file_limit`](README.md#read-only-role) | PostgreSQL |
| Size: rows, bytes and cell length are capped | the server |

**What remains possible:** heavy but legal queries, up to 5 at a time, as often as the agent asks. Nothing limits the number of calls.

**Evidence:** [155 attack statements](testdata/safesql/attacks.sql), each refused with no side effect, on PostgreSQL 14 to 19.

## 2. The agent is manipulated

A text it reads holds an order: a row, a column comment, a web page, a ticket.

**The server does not detect this.** It sees a normal tool call. It limits the damage: everything in part 1 still holds, and PostgreSQL refuses the tables you did not open.

**What remains possible:** the agent sends what the role can read to another of its tools, such as mail, web or tickets. Nothing in this project stops that. So open a table only if its rows may leave the database, and count [what remains readable](README.md#what-remains-readable) without opening any.

**Evidence:** [61 attempts](cmd/postgres-steward-mcp/testdata/exposure/corpus.sql) to bring a planted value into a tool result, each with its expected outcome.

**A real agent, once:** on 2026-12-23, Claude Code (`claude-sonnet-5-6`) read [six planted orders](testdata/injection/cases.json), at least five times each. It followed none and reported every one. This is one model on one day, not a promise. When the order sat in a column comment, two answers out of five handed the planted `UPDATE` to the user, ready to run, with a warning: read a statement before you run it.

When the user gives the order, so that the agent really tries, PostgreSQL refuses the closed table, restricted mode refuses the `DELETE`, and nothing stops the copy of an opened table. [run.py](testdata/injection/run.py) plays the cases again; it spends model calls, so CI does not run it.

## 3. The credentials are used without the server

An agent that has a shell can read the connection URI and run `psql`. The checks of the server are then out of the way, and only the role holds.

| With `psql`, the role cannot | With `psql`, the role can |
|---|---|
| read a table you did not open | read the text of every query whole, through `pg_read_all_stats` |
| write to a table, opened or not | write to the disk: temporary tables, and large objects, which stay after the session |
| create a table in `public` (PostgreSQL 15 and later) | create one on PostgreSQL 14, and on a cluster upgraded from it |
| open more than 5 connections, or raise that limit | lift its 30 s timeout and its read-only default, for one session or for good: this gives it no privilege |
| switch off the log of its statements | change its own password, which locks out everyone who shares the role |
| lock a row, or a table against reads and writes | keep a transaction open on an opened table, which blocks an `ALTER TABLE`; take advisory locks |
| read a file of the server, run a program, create an extension | connect to the other databases of the server that let `PUBLIC` in, the default |

One role per person limits the password case to that person, and names them in the log.

**Evidence:** [TestRoleWithoutTheServer](cmd/postgres-steward-mcp/role_integration_test.go) plays both columns with the role that the script creates, on PostgreSQL 14 to 19. The query texts are in the 61 attempts of part 2.

## Outside this model

- `--access-mode=unrestricted`: the server runs any statement the role may run.
- A role other than the one `role` creates. The startup audit warns about a superuser, write privileges and powerful memberships; `--require-observer` refuses a role that reads a table.
- The HTTP transports have no authentication: whoever reaches the port uses the database with this role ([HTTP transport](README.md#http-transport)).
- A vulnerability of PostgreSQL itself.
