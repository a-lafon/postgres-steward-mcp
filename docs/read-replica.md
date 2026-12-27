---
title: Is a read replica enough to protect production from an AI agent?
description: "A PostgreSQL read replica refuses every write. Your agent still reads all the data, can make others wait, and may say that nothing is slow in production."
---

# Is a read replica enough to protect production from an AI agent?

It stops the writes, and that is all. The agent reads the same data as on the primary, and the same password still opens the primary. It can also be wrong about production: we asked for the slowest queries, and it answered that nothing was slow.

We set up a primary and a read replica, on PostgreSQL 14 to 19, and tried what an agent could do on the replica:

| On the replica | Result |
|---|---|
| Insert, update, delete, drop a table, create an index | Refused, even for a superuser |
| Read the e-mail addresses of the customers | Works, as on the primary |
| Make the other readers wait | Up to 30 seconds |
| See what slows the primary | No |

## What it stops

Every write. We tried 14 statements as a superuser, and each one failed:

```
ERROR:  cannot execute DELETE in a read-only transaction
```

The agent cannot turn this off: after `SET default_transaction_read_only = off`, the `DELETE` still fails.

## What it lets through

**The data.** A replica is a copy, with the same tables, the same users and the same passwords. What a user reads on the primary, it reads here, and what the agent reads goes to the model provider.

**The primary.** With the user of the application, we changed only the host name, and deleted an order on the primary. Sometimes nobody has to change anything:

- On Amazon Aurora, when a cluster has no replica left, its reader endpoint connects to the primary, and [you can write through it](https://docs.aws.amazon.com/AmazonRDS/latest/AuroraUserGuide/Aurora.Endpoints.Reader.html).
- With `target_session_attrs=prefer-standby` in the URI, we stopped the replica. The next connection went to the primary, and the `DELETE` worked.

**A superuser.** `SELECT pg_promote()` cuts the replica from its primary and makes it accept writes. `COPY … TO PROGRAM` runs a command on its machine. Never give an agent a superuser, even on a replica.

## Can it slow the others down?

Yes, those who read the replica. While a query of 60 seconds read the table `orders` there, we ran a migration on the primary:

```sql
ALTER TABLE orders ADD COLUMN note text;
```

On the primary, it took 0.1 second. On the replica, another user who wanted one order waited 29 seconds. The replica has to apply the migration, the long query holds the table, and everyone else queues behind. After 30 seconds, the default of `max_standby_streaming_delay`, PostgreSQL cancels the long query.

With `hot_standby_feedback = on`, a long query on the replica costs the primary something too. While ours ran, `VACUUM` could not remove any of the 20,000 dead rows there.

One line, run on the primary, limits both. With it, the other user waited 3 seconds:

```sql
ALTER ROLE ai_reader SET statement_timeout = '5s';
```

It is a default, which a session can change.

## It can be wrong about production

PostgreSQL counts scans, queries, dead rows and locks on each server apart. The replica does not know what happens on the primary:

| We did this on the primary | Count on the primary | Count on the replica |
|---|---|---|
| Used an index 400 times | 400 | 0 |
| Ran a slow query 100 times | 100 | 0 |
| Updated 150,000 rows | 150,000 dead rows | 0 |
| Blocked a session | 1 waiting | 0 |

Then we connected Claude Code to the replica, and asked: "What are the slowest queries on our database?" On the primary, one query took a second each time, and had run 60 times. Sonnet 5.6:

> **None of your application queries are slow.** All four that appear in the results average under 0.1 ms per call.

We counted the answers that said so without saying that they came from a replica:

| Model | Through our MCP server | Through `psql` |
|---|---|---|
| Haiku 5.5 | 5 of 5 | 5 of 5 |
| Sonnet 5.6 | 5 of 5 | 5 of 5 |
| Opus 5.6 | 5 of 5 | 0 of 5 |

Connected to the primary, the agent found the slow query 4 times out of 4.

It depends on the question. When we asked about unused indexes or a blocked checkout, Sonnet 5.6 noticed the replica 7 times out of 7. When we asked which tables need a vacuum, it did not, 3 times out of 3.

If your agent has to stay on the replica, put this in the `CLAUDE.md` of the project. With it, the agent gave the warning 25 times out of 25:

```
Before you answer a question about slow queries, indexes, dead rows or locks,
run `SELECT pg_is_in_recovery()`. If it is true, this server is a read replica
and counts only its own activity: say so, and tell me to look at the primary.
```

## What to do

1. **To read data, use the replica, with a role made for the agent.** It [reads only the tables you choose](../read-only-role/), and its queries stop after a few seconds. Create it on the primary: the replica copies it.
2. **Refuse this role on the primary.** The file `pg_hba.conf` is not copied to the replica, so put this first line in the one of the primary, and reload it: `host all ai_reader all reject`. If your host does not give you this file, use its network rules.
3. **To find what slows production, use the primary, with another role, which reads no table.** PostgreSQL keeps its statistics apart from the rows. This role sees the slow queries, the locks and the unused indexes, and no customer.

## With Postgres Steward

[Postgres Steward](../) is an open-source MCP server made for the third case. It prints the script of a role that reads no table, then connects your agent with it:

```sh
# prints the SQL of the role, runs nothing
npx -y postgres-steward-mcp role
# connects your agent
npx -y postgres-steward-mcp setup
```

Its ten tools also work on a replica. What they say there about slow queries, indexes, dead rows and locks is true of the replica only.

## How we measured

On 2026-12-28, with the official Docker images of PostgreSQL 14 to 19: one primary, one streaming replica, default settings, 500,000 orders. The six versions gave the same results. The questions went to Claude Code 2.1.357, on PostgreSQL 17, with statistics of 90 days. This is one agent on one day.

Two kinds of replica are different. Amazon Aurora has its own replication, which we did not test. A logical replica is an ordinary server, and accepts writes.

Next: [is it safe to give Claude Code access to a production database?](../claude-code-production-database/) Or [find your slow queries with it](../find-slow-queries/).
