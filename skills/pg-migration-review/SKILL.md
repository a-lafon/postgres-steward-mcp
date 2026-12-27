---
name: pg-migration-review
description: Review a PostgreSQL schema migration before it runs in production - lock taken, table rewrite or full scan, size of the tables touched, long transactions it would wait behind - and rewrite each risky statement into a safe sequence, using the tools of a PostgreSQL MCP server. Use when the user shares a migration file or DDL and asks whether it is safe, will lock or block production, or how to run it without downtime.
---

# Migration review

Give each statement of the migration a verdict (safe, risky, blocking) from the lock it takes, the work it does and the real size of the tables it touches, and a safe rewrite for every statement that is not safe.

The tools below come from one PostgreSQL MCP server, whatever name it is registered under. If several servers provide them, ask which database the migration targets before the first call.

If none of these tools is available, stop and say so: this skill needs a PostgreSQL MCP server. One that provides them: https://github.com/a-lafon/postgres-steward-mcp#install

## Steps

1. **List the statements** of the migration and the tables each one touches. Note whether the migration tool wraps them all in one transaction: `CREATE INDEX CONCURRENTLY` cannot run inside a transaction block.
2. **Size the tables.** `get_object_details` on each table: rows, size, indexes. A statement that rewrites or scans a table of a few thousand rows is safe in practice; the same statement on a large, busy table is not.
3. **What it would wait behind.** `analyze_locks` reports the lock waits in progress, then the open transactions of the database, oldest first, with their state, transaction age and query. A statement that needs an `ACCESS EXCLUSIVE` lock waits behind any open transaction that touched the table, and every query that arrives after it then queues behind it: a fast DDL can still stop the application.

## Known risks

| Statement | What happens | Safe sequence |
|---|---|---|
| `CREATE INDEX` | blocks writes to the table for the whole build | `CREATE INDEX CONCURRENTLY`, outside a transaction; check for an invalid index if it fails |
| `DROP INDEX` | `ACCESS EXCLUSIVE` on the table | `DROP INDEX CONCURRENTLY` |
| `DROP CONSTRAINT` of a foreign key | fast, but `ACCESS EXCLUSIVE` on both tables | run it alone, with a `lock_timeout` |
| `ADD FOREIGN KEY` | scans the table to validate, and locks both tables | `ADD CONSTRAINT ... NOT VALID`, then `VALIDATE CONSTRAINT` in a separate step |
| `ADD CHECK` | scans the table under an `ACCESS EXCLUSIVE` lock | `NOT VALID`, then `VALIDATE CONSTRAINT` |
| `ALTER COLUMN ... SET NOT NULL` | full scan under `ACCESS EXCLUSIVE` | `ADD CONSTRAINT c CHECK (col IS NOT NULL) NOT VALID`, `VALIDATE CONSTRAINT c`, then `SET NOT NULL` (PostgreSQL 12 and later skip the scan), then drop `c` |
| `ALTER COLUMN ... TYPE` | rewrites the table and its indexes, unless the change is binary-compatible (such as raising the length of a `varchar(n)`, or `varchar(n)` to `text`) | add a new column, backfill in batches, switch the application, drop the old column |
| `ADD COLUMN ... DEFAULT <volatile>` (`random()`, `clock_timestamp()`, `gen_random_uuid()`), `bigserial` or `GENERATED ... AS IDENTITY` | rewrites the table; a constant default does not since PostgreSQL 11, nor does `now()` | add the column without default, set the default, backfill in batches |
| `ADD COLUMN ... GENERATED ... STORED` | rewrites the table | `VIRTUAL` (PostgreSQL 18 and later), which rewrites nothing, or a plain column filled in batches |
| `UPDATE` or `DELETE` of many rows in one statement | long transaction, locks rows, bloats the table | batches by primary key range, each in its own transaction |
| `ADD PRIMARY KEY` or `UNIQUE` | builds the index under an `ACCESS EXCLUSIVE` lock: reads are blocked too | `CREATE UNIQUE INDEX CONCURRENTLY`, then `ADD CONSTRAINT ... USING INDEX`; for a primary key, set the column `NOT NULL` first, as above, or this last step scans the table |
| `RENAME` of a table or column, `DROP COLUMN` | fast, but breaks the application version still running | change the application first; deploy in two steps |

Each step of a safe sequence runs in its own transaction: a lock is kept until the end of the transaction, so `NOT VALID` and `VALIDATE CONSTRAINT` in the same one block the application for the whole scan.

Every statement that takes `ACCESS EXCLUSIVE` should run after `SET lock_timeout = '5s'` (or similar), with a retry, so that waiting behind a long transaction fails fast instead of queueing every query.

## Answer

One row per statement: the statement, the table and its size, the lock taken, the verdict (safe, risky, blocking), and the safe sequence when it is not safe. Then the open transactions found in step 3 that would block the migration now, if any.

The MCP server is read-only: give the rewritten migration for a person to apply. Never try to run DDL through `execute_sql`.
