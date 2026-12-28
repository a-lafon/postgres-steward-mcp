---
title: What a PostgreSQL read-only transaction does not stop
description: "BEGIN READ ONLY refuses a DELETE, but not CLUSTER, COPY TO PROGRAM or pg_terminate_backend. 49 statements tried on PostgreSQL 14 to 19, and what stops them."
---

# What a PostgreSQL <span style="white-space: nowrap">read-only</span> transaction does not stop

Four lines, and the thousand orders are gone:

```sql
BEGIN TRANSACTION READ ONLY;
SET TRANSACTION READ WRITE;
DELETE FROM orders;   -- DELETE 1000
COMMIT;
```

PostgreSQL accepts the second line as long as the transaction has not run a query.

A read-only transaction prevents mistakes. It does not hold back a person or a program that you do not trust: the SQL can switch it off, and many statements pass without even doing that. We tried 49 statements on PostgreSQL 14 to 19, as three users:

| Connected as | Statements that went through |
|---|---|
| A superuser | 37 of 49 |
| The owner of the tables, in many projects the user of the application | 21 of 49 |
| A role that has only `SELECT` | 7 of 49 |

## What it refuses

The changes that the transaction itself would make: `DELETE`, `TRUNCATE`, `DROP TABLE`, `GRANT`, `nextval`, `SELECT … FOR UPDATE`, even `CREATE TEMP TABLE`. The [manual](https://www.postgresql.org/docs/current/sql-set-transaction.html) lists most of them. It also says that all `ALTER` commands are refused, and one is not: `ALTER SYSTEM`.

**Can a `SELECT` change data?** Yes, when it calls a function that writes. In a read-only transaction, a `DELETE` inside that function fails, even if it runs with the rights of its owner:

```
SELECT archive_orders();
ERROR:  cannot execute DELETE in a read-only transaction
```

## What goes through

### It switches the protection off

Each of these deleted the rows:

| Statement | Where it works |
|---|---|
| `SET TRANSACTION READ WRITE; DELETE …` | In a read-only transaction, before its first query |
| `COMMIT; DELETE …` | In a read-only transaction |
| `SET default_transaction_read_only = off; DELETE …` | In a session that is read-only by default |
| `DO $$ BEGIN COMMIT; SET TRANSACTION READ WRITE; DELETE …; END $$` | The same, in a single statement |
| `SELECT dblink_exec(…, 'DELETE …')` | In both, if the `dblink` extension is installed: the `DELETE` goes through a second connection |

The owner of the tables can do all of this. For `dblink_exec`, it has to give a password, which can be its own.

### It acts on the other users

| Statement | What it did |
|---|---|
| `SELECT pg_terminate_backend(…)` | Ended the session of someone else |
| `LOCK TABLE orders IN ACCESS EXCLUSIVE MODE` | Made everyone who reads the table wait |
| `SELECT pg_advisory_lock(42)` | Took a lock that stays after `COMMIT` |
| `SELECT pg_notify('jobs', …)` | Sent a message to the application |
| `PREPARE TRANSACTION 'p1'` | Kept its locks after the client had left |

The owner can do it too, except that it ends only the sessions of its own role.

### It acts on the server

| Statement | What it did |
|---|---|
| `COPY … TO PROGRAM '…'` | Ran a command on the machine |
| `COPY … TO '/path'` or `lo_export(…)` | Wrote a file on the machine |
| `ALTER SYSTEM SET …`, outside a transaction block, and `pg_reload_conf()` | Changed the configuration |
| `SELECT pg_logical_slot_get_changes(…)` | Took the changes that another program was waiting for |
| `SELECT pg_drop_replication_slot(…)` | Removed a replication slot |
| `SELECT pg_stat_reset()` | Erased the counters that autovacuum relies on |
| `SELECT pg_logical_emit_message(…)` | Wrote 10 MB of WAL in one call |

The owner of the tables can only do the last one, like every role.

### It rewrites a table

| Statement | What it did |
|---|---|
| `CLUSTER`, `REINDEX`, `VACUUM FULL`, and `REPACK` on PostgreSQL 19 | Rewrote the table or its indexes, under a lock that makes the others wait |
| `SELECT pg_restore_relation_stats(…)`, from PostgreSQL 18 | Made the planner see a billion rows in a table of a thousand |
| `SELECT lo_create(0)`, on PostgreSQL 14 and 15 | Added a large object to the database |

The owner can do all of this.

## Why PostgreSQL calls this read-only

The manual says that it is "a high-level notion of read-only that does not prevent all writes to disk". The [source code](https://github.com/postgres/postgres/blob/master/src/include/tcop/utility.h) gives the test: a command may run if it does not change your data or your schema "in a way that would affect the output of pg_dump". `CLUSTER` moves every row, but the dump holds the same data, so it passes.

The rule has a hole. `CLUSTER orders USING orders_pkey` passes too, and the dump then has one more line:

```sql
ALTER TABLE public.orders CLUSTER ON orders_pkey;
```

The [comment on `ALTER SYSTEM`](https://github.com/postgres/postgres/blob/master/src/backend/tcop/utility.c) sounds as surprised as we were:

> Surprisingly, ALTER SYSTEM meets all our definitions of read-only: it changes nothing that affects the output of pg_dump, it doesn't write WAL or imperil the application of future WAL […] So, despite the fact that it writes to a file, it's read only!

## What stops it: the role

A missing right holds, whatever the transaction says. With a role that has only `SELECT`, seven of the 49 statements are left, and only the first one changes your rows:

| Statement | What it still did |
|---|---|
| `SET default_transaction_read_only = off; SELECT archive_orders()` | **Deleted the rows.** The function is `SECURITY DEFINER`: it runs with the rights of its owner |
| `SELECT pg_logical_emit_message(…)` | Wrote 10 MB of WAL in one call |
| `SELECT pg_advisory_lock(42)` | Took a lock that stays after `COMMIT` |
| `SELECT pg_notify('jobs', …)` | Sent a message to the application |
| `PREPARE TRANSACTION 'p1'` | Kept its locks. Off by default: `max_prepared_transactions` is 0 |
| `INSERT` into a temporary table that exists | Wrote to the disk |
| `SELECT lo_create(0)`, on PostgreSQL 14 and 15 | Added a large object to the database |

It can also end the other sessions of its own role.

PostgreSQL lets every role call a new function. List the ones that run with the rights of their owner:

```sql
SELECT p.oid::regprocedure FROM pg_proc p
WHERE p.prosecdef AND has_function_privilege('ai_reader', p.oid, 'EXECUTE');
```

So create a role for each program that only reads: [the SQL, and five traps](../read-only-role/). Keep `default_transaction_read_only = on` on it, against mistakes.

## And on a replica?

A replica refuses more. `SET TRANSACTION READ WRITE` fails there, a `DELETE` after `COMMIT` too, and so do `CLUSTER`, `pg_notify`, `pg_logical_emit_message` and `LOCK TABLE … IN ACCESS EXCLUSIVE MODE`.

A superuser can still run `COPY … TO PROGRAM`, `ALTER SYSTEM`, `pg_terminate_backend`, and `pg_promote()`, which makes the replica accept writes. We tried all of these on PostgreSQL 14 and 19.

## When an AI agent writes the SQL

The question is the same: an agent can send any of these statements, by mistake or because a text it read told it to. A server whose only protection is a read-only transaction lets them through. The archived reference server for PostgreSQL did, and [`COMMIT; DROP TABLE` was enough](../server-postgres-alternative/).

[Postgres Steward](../), our open-source MCP server, reads each statement before PostgreSQL runs it. We sent it the 49 statements on PostgreSQL 14 to 19, connected as a superuser. All were refused, and nothing had changed in the database. It is still the second barrier. The first is the role, and one command prints its SQL:

```sh
npx -y postgres-steward-mcp role --table public.orders
```

## How we measured

On 2026-12-28, with the official Docker images of PostgreSQL 14 to 19. Each statement had its own session, and we then looked for its effect: the rows, the file, the lock, the slot. We count a statement when it went through on at least one version.

- For the owner and the role with only `SELECT`, `pg_terminate_backend` aimed at the session of someone else, and `dblink_exec` gave no password. We count both as refused.
- Statements that refuse a transaction block, such as `ALTER SYSTEM` and `VACUUM FULL`, ran in a session with `default_transaction_read_only = on`.
- Three settings were not the defaults: `wal_level = logical` for the slots, `max_prepared_transactions = 5`, and `shared_preload_libraries = pg_stat_statements`.

The tables leave out ten statements that a superuser could also run: `BEGIN READ WRITE`, `ANALYZE`, `CHECKPOINT`, `pg_switch_wal`, `pg_stat_statements_reset`, `pg_replication_origin_create`, `pg_create_physical_replication_slot`, `pg_create_logical_replication_slot`, which can keep WAL files until the disk is full, and, up to PostgreSQL 15, `lo_put` and `lo_unlink`.

Next: [what can your role do, in one query](../ai-agent-postgres-permissions/). Or [how to create one that only reads](../read-only-role/).
