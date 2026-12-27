---
title: Is this PostgreSQL migration safe to run in production?
description: Which ALTER TABLE and CREATE INDEX statements lock a table, measured on PostgreSQL 14 to 19, how to run them without downtime, and how Claude Code can check yours.
---

# Is this PostgreSQL migration safe to run in production?

A migration can stop your application in two ways:

- It works on a large table, and nobody else can use the table until it ends. This depends on the statement.
- It waits for a lock, and every query that comes after it waits too. This depends on what your database is doing at that moment.

The answers below are measured. Each statement ran on PostgreSQL 14, 15, 16, 17, 18 and 19 while a second connection tried to read the table, then to write to it. The six versions gave the same answers. You can [measure your own statement](#measure-your-own-statement), or [have Claude Code check the whole file](#have-claude-code-check-the-whole-file).

## Slow on a large table

These statements read or rewrite the whole table. With a few thousand rows, nobody notices. With millions, the application stops.

| Statement | Until it ends, the application | Write instead |
|---|---|---|
| `ALTER COLUMN … TYPE`, such as `integer` to `bigint` or `text` to `varchar(50)` | cannot read or write | [A new column](#change-the-type-of-a-column) |
| `ADD COLUMN` with a value computed for each row: `gen_random_uuid()`, `clock_timestamp()`, `bigserial`, identity | cannot read or write | [The column, then the values](#add-a-column-with-a-value-for-each-row) |
| `ADD COLUMN … GENERATED … STORED` | cannot read or write | `VIRTUAL`, from PostgreSQL 18 |
| `SET NOT NULL` | cannot read or write | [A check first](#make-a-column-not-null) |
| `ADD CHECK` | cannot read or write | [`NOT VALID` first](#add-a-check-or-a-foreign-key) |
| `ADD UNIQUE`, `ADD PRIMARY KEY` | cannot read or write | [The index first](#add-an-index-a-unique-constraint-or-a-primary-key) |
| `REINDEX INDEX` | cannot read or write | `REINDEX INDEX CONCURRENTLY` |
| `ADD FOREIGN KEY` | cannot write, to either table | [`NOT VALID` first](#add-a-check-or-a-foreign-key) |
| `CREATE INDEX` | cannot write | [`CONCURRENTLY`](#add-an-index-a-unique-constraint-or-a-primary-key) |
| `UPDATE` of every row | cannot write to the rows already updated | Batches, each in its own transaction |

## Fast, once they have the lock

These statements do not read the table, whatever its size. They still need it for themselves for an instant, even against reads.

- `ADD COLUMN` without a default, or with the same one for every row: `DEFAULT 'web'`, `DEFAULT now()`
- `DROP COLUMN`, `RENAME`, `SET DEFAULT`, `DROP INDEX`, `DROP CONSTRAINT`
- `varchar(20)` to `varchar(50)`, or to `text`
- `ADD CONSTRAINT … NOT VALID`. For a foreign key, reads still pass

Two traps. Dropping a foreign key also locks the table it points to. And `RENAME` or `DROP COLUMN` breaks the version of your application that is still running: change the application first.

## How a fast statement stops everything

A report started reading `orders` ten minutes ago. You add a column. PostgreSQL waits for the report's transaction to end, and every query on `orders` that comes after your `ALTER TABLE` waits behind it. The application is down, because of a statement that has almost nothing to do.

Put a limit on the wait:

```sql
SET lock_timeout = '5s';
ALTER TABLE orders ADD COLUMN delivered_at timestamptz;
```

After five seconds, PostgreSQL answers `canceling statement due to lock timeout`. The column is not added, the queries go on, and you try again later.

## The safe way to write each one

**Run each statement below in its own transaction.** A lock is kept until the transaction ends: `NOT VALID` and `VALIDATE` in the same one stop the application as long as the plain statement would.

### Make a column NOT NULL

```sql
ALTER TABLE orders ADD CONSTRAINT customer_set
  CHECK (customer_id IS NOT NULL) NOT VALID;
-- Reads the whole table. The application keeps reading and writing.
ALTER TABLE orders VALIDATE CONSTRAINT customer_set;
-- Fast: the check already proves it.
ALTER TABLE orders ALTER COLUMN customer_id SET NOT NULL;
ALTER TABLE orders DROP CONSTRAINT customer_set;
```

From PostgreSQL 18, two statements do it:

```sql
ALTER TABLE orders ADD CONSTRAINT customer_set NOT NULL customer_id NOT VALID;
ALTER TABLE orders VALIDATE CONSTRAINT customer_set;
```

### Add a check or a foreign key

```sql
ALTER TABLE orders ADD CONSTRAINT orders_customer
  FOREIGN KEY (customer_id) REFERENCES customers (id) NOT VALID;
ALTER TABLE orders VALIDATE CONSTRAINT orders_customer;
```

New rows are checked from the first statement. The second one checks the old rows.

### Add an index, a unique constraint or a primary key

```sql
CREATE UNIQUE INDEX CONCURRENTLY orders_token_key ON orders (token);
ALTER TABLE orders ADD CONSTRAINT orders_token_key
  UNIQUE USING INDEX orders_token_key;
```

For a plain index, the first line is enough, without `UNIQUE`. For a primary key, [make the column `NOT NULL`](#make-a-column-not-null) before the last line, which otherwise reads the whole table.

If `CONCURRENTLY` fails, for instance on a duplicate, it leaves an invalid index: drop it, then start again.

It does not run inside a transaction, and most migration tools open one. To turn it off:

| Tool | In the migration |
|---|---|
| [Rails](https://api.rubyonrails.org/classes/ActiveRecord/Migration.html#method-c-disable_ddl_transaction-21) | `disable_ddl_transaction!` |
| [Django](https://docs.djangoproject.com/en/stable/ref/contrib/postgres/operations/#concurrent-index-operations) | `atomic = False`, and `AddIndexConcurrently` |
| [Alembic](https://alembic.sqlalchemy.org/en/latest/api/runtime.html#alembic.runtime.migration.MigrationContext.autocommit_block) | `with op.get_context().autocommit_block():` |
| [Knex](https://knexjs.org/guide/migrations.html#transactions-in-migrations) | `exports.config = { transaction: false }` |

### Add a column with a value for each row

```sql
ALTER TABLE orders ADD COLUMN token uuid;
ALTER TABLE orders ALTER COLUMN token SET DEFAULT gen_random_uuid();
-- The new rows have a token. Then the old ones, batch after batch:
UPDATE orders SET token = gen_random_uuid()
  WHERE id BETWEEN 1 AND 10000 AND token IS NULL;
```

### Change the type of a column

There is no short way. Add a column of the new type, have the application write to both, fill the old rows batch after batch, have the application read the new column, then drop the old one.

## Measure your own statement

Use a copy of the database, never production: the lock is kept until `ROLLBACK`. In a new `psql` session:

```sql
BEGIN;
SELECT pg_relation_filenode('orders');
ALTER TABLE orders ALTER COLUMN total_cents TYPE bigint;  -- your statement
SELECT pg_relation_filenode('orders');
SELECT seq_tup_read FROM pg_stat_xact_user_tables
  WHERE relid = 'orders'::regclass;
SELECT mode FROM pg_locks
  WHERE pid = pg_backend_pid() AND relation = 'orders'::regclass;
ROLLBACK;
```

- The first number changed: the table was rewritten.
- `seq_tup_read` is the number of rows it had to read. Zero is fast at any size.
- `AccessExclusiveLock` stops reads and writes. `ShareLock` and `ShareRowExclusiveLock` stop writes. `ShareUpdateExclusiveLock` stops neither.

To catch risky statements before a review, [Squawk](https://squawkhq.com/) reads your SQL files, and [strong_migrations](https://github.com/ankane/strong_migrations) checks Rails migrations.

## Have Claude Code check the whole file

Neither these tables nor a linter know two things: how large your tables are, and which transactions are open right now. An agent connected to the database can read both.

```sh
npx -y postgres-steward-mcp setup
```

It asks for the URI of the database: give it [a role that can only read](../read-only-role/). It then connects Claude Code or Codex, and installs the skill `pg-migration-review`. Ask:

> Is this migration safe to run in production? @migrations/0042_order_tracking.sql

The skill sizes each table, looks for the transactions that would hold the migration back, and gives a verdict per statement. We gave a Claude agent a migration of four statements, for a made-up shop with 15 million orders where a report had left its transaction open. Its answer, shortened:

> **No, do not run it as written.**

| Statement | Lock | Verdict | Safe sequence |
|---|---|---|---|
| `ADD COLUMN delivered_at` | `ACCESS EXCLUSIVE`, no rewrite or scan | Risky: nothing limits the wait for the lock | set `lock_timeout` first |
| `ADD COLUMN tracking_token … DEFAULT gen_random_uuid()` | `ACCESS EXCLUSIVE` while the whole table is rewritten | Blocking (reads and writes) | add the column empty, set the default, backfill in batches, then `NOT NULL` |
| `CREATE INDEX` | `SHARE` for the whole build | Blocking (writes) | `CREATE INDEX CONCURRENTLY` |
| `ADD CONSTRAINT … CHECK` | `ACCESS EXCLUSIVE` during a full scan | Blocking (reads and writes) | `NOT VALID`, then `VALIDATE CONSTRAINT` |

> **In the way right now:** pid 635, `nightly-report`, has been idle in transaction since 18:35 UTC. It read `shop.orders` and still holds a lock on it.

It then wrote the safe version of the file. We ran that version on a small copy of the shop: every statement passed.

The agent runs none of it: the server refuses any statement that writes. You read the new file, try it on a copy, and run it yourself.
