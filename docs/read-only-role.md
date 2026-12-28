---
title: A read-only PostgreSQL role for an AI agent
description: The SQL that creates a read-only Postgres user for Claude, Codex or any AI agent, and five traps that let a read-only role write, each tested on PostgreSQL 14 and 17.
---

# A read-only PostgreSQL role for an AI agent

An MCP server can refuse a statement. An agent that has a shell can also run `psql` with the same URI, and then only PostgreSQL decides. So start with the role.

## The SQL

As a superuser, connected to your database, here called `app`:

```sql
CREATE ROLE ai_reader LOGIN PASSWORD 'change-me' CONNECTION LIMIT 5;
ALTER ROLE ai_reader SET default_transaction_read_only = on;
ALTER ROLE ai_reader SET statement_timeout = '30s';
GRANT CONNECT ON DATABASE app TO ai_reader;
GRANT USAGE ON SCHEMA public TO ai_reader;
GRANT SELECT ON public.orders, public.products TO ai_reader;
```

Name the tables one by one. What the agent reads goes to the model provider, so open a table only if its rows may leave.

## Five traps

We ran each of these on PostgreSQL 14 and 17, as `ai_reader`.

### 1. A function can write for it

The role above has `SELECT` and nothing else. It still emptied `orders`:

```sql
-- written long ago by the owner of the tables
CREATE FUNCTION wipe_orders() RETURNS void LANGUAGE sql SECURITY DEFINER
AS 'DELETE FROM public.orders';

-- as ai_reader
SET default_transaction_read_only = off;
SELECT wipe_orders();   -- 0 rows left
```

A `SECURITY DEFINER` function runs with the rights of its owner, and PostgreSQL lets everyone run a new function. List yours, then close the ones that write:

```sql
SELECT p.oid::regprocedure FROM pg_proc p
WHERE p.prosecdef AND has_function_privilege('ai_reader', p.oid, 'EXECUTE');

REVOKE EXECUTE ON FUNCTION wipe_orders() FROM PUBLIC;
```

The application needs its own `GRANT EXECUTE` if it relied on `PUBLIC`.

### 2. "Read-only by default" is only a default

`default_transaction_read_only` and `statement_timeout` are settings that any session can change, and that the role can even change for good on itself. They prevent accidents. What stops a write is the missing `INSERT`, `UPDATE` and `DELETE`: with the default switched off, an `INSERT` still ends in `permission denied for table orders`. More in [what a read-only transaction does not stop](../read-only-transaction/).

### 3. `pg_read_all_data` opens everything, for ever

It is the shortest way to a read-only user, and it reads every table of every schema, including the ones you will create next year. `GRANT SELECT ON ALL TABLES IN SCHEMA public` stops at the tables that exist today, but it opens those with emails and tokens too.

### 4. On PostgreSQL 14, everyone can create tables in `public`

So can your read-only role. PostgreSQL 15 changed this, but a cluster upgraded from an older version keeps the old rule:

```sql
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
```

### 5. It can still fill the disk

Every role may create temporary tables and large objects. `REVOKE TEMPORARY ON DATABASE app FROM PUBLIC` closes the first, if your application does not use them. A big sort also writes to the disk: `ALTER ROLE ai_reader SET temp_file_limit = '1GB'` stops it, and a session cannot raise it.

## Check what the role can read

```sql
SELECT n.nspname AS schema, c.relname AS name
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f')
  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
  AND has_schema_privilege('ai_reader', n.oid, 'USAGE')
  AND has_any_column_privilege('ai_reader', c.oid, 'SELECT')
ORDER BY 1, 2;
```

A table you did not open is there? It was granted to `PUBLIC`, or to a role that `ai_reader` belongs to.

To see everything else it can do, from `DROP TABLE` to running programs on the server: [what can your AI agent do to your PostgreSQL database?](../ai-agent-postgres-permissions/)

## The same, in one command

[Postgres Steward](../) prints this kind of script for you, with the rights its tools need to see slow queries and locks, and warns at startup when the role can do more than read:

```sh
npx -y postgres-steward-mcp role --table public.orders --table public.products
```

It runs nothing: you read the script, then you run it. Next: [connect Claude Code](../claude-code/), [Codex](../codex/) or [Cursor](../cursor/).
