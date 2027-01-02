---
title: What can your AI agent do to your PostgreSQL database?
description: "One query shows what a PostgreSQL role can do: delete rows, drop tables, read everything, run programs on the server. Checked on PostgreSQL 14 to 19."
---

# What can your AI agent do to your PostgreSQL database?

Whatever its role can do. Instructions and MCP servers add limits on top, but an agent that has a shell can go around them with `psql`. Then only the role is left.

## Check what a PostgreSQL role can do

Connect with the URI that your agent uses, and run the query below. It reads the catalogs of PostgreSQL and changes nothing. With the user of an application, which owns its tables, it answers:

```
 connects as                                 | shop_app
 is a superuser                              | no
 can change or delete rows                   | 6 of 8 tables and views
 can drop tables                             | 8 of 8 tables and views
 can drop this database                      | YES
 can read rows                               | 8 of 8 tables and views
 tables where row-level security limits it   | 0
 can use replication                         | no
 can create tables in                        | a new schema, billing, public
 can run programs on the server              | no
 can read or write files on the server       | no
 can create roles                            | no
 can call functions that run as another role | 0
 can switch to another role                  | no
```

This is often the user in the `.env` file of a project, and an agent that works there can use it. The query:

```sql
WITH tables AS (
  SELECT count(*) AS total,
    count(*) FILTER (WHERE reads) AS can_read,
    count(*) FILTER (WHERE writes) AS can_write,
    count(*) FILTER (WHERE drops) AS can_drop,
    count(*) FILTER (WHERE (reads OR writes)
      AND row_security_active(id)) AS by_row
  FROM (
    SELECT c.oid AS id,
      has_schema_privilege(n.oid, 'USAGE')
        AND has_any_column_privilege(c.oid, 'SELECT') AS reads,
      has_schema_privilege(n.oid, 'USAGE')
        AND (c.relkind IN ('r', 'p')
          OR pg_relation_is_updatable(c.oid, true) > 0)
        AND (has_table_privilege(c.oid, 'INSERT, UPDATE, DELETE, TRUNCATE')
          OR has_any_column_privilege(c.oid, 'INSERT, UPDATE')) AS writes,
      pg_has_role(c.relowner, 'MEMBER')
        OR pg_has_role(n.nspowner, 'MEMBER') AS drops
    FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
    WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f')
      AND n.nspname !~ '^(pg_|information_schema$)') AS each_one
)
SELECT "this role", CASE answer
    WHEN 'true' THEN 'YES' WHEN 'false' THEN 'no' ELSE answer END AS answer
FROM tables, pg_roles me, LATERAL (VALUES
  ('connects as', me.rolname::text),
  ('is a superuser', me.rolsuper::text),
  ('can change or delete rows',
    can_write || ' of ' || total || ' tables and views'),
  ('can drop tables',
    can_drop || ' of ' || total || ' tables and views'),
  ('can drop this database', (
    SELECT pg_has_role(datdba, 'MEMBER')::text
    FROM pg_database WHERE datname = current_database())),
  ('can read rows',
    can_read || ' of ' || total || ' tables and views'),
  ('tables where row-level security limits it', by_row::text),
  ('can use replication',
    (me.rolsuper OR me.rolreplication)::text),
  ('can create tables in', (
    SELECT coalesce(string_agg(name, ', ' ORDER BY name), 'no schema')
    FROM (SELECT nspname::text FROM pg_namespace
        WHERE nspname !~ '^(pg_|information_schema$)'
          AND has_schema_privilege(oid, 'CREATE')
      UNION ALL SELECT 'a new schema'
        WHERE has_database_privilege(current_database(), 'CREATE')
    ) AS schemas (name))),
  ('can run programs on the server',
    pg_has_role('pg_execute_server_program', 'MEMBER')::text),
  ('can read or write files on the server',
    (pg_has_role('pg_read_server_files', 'MEMBER')
      OR pg_has_role('pg_write_server_files', 'MEMBER'))::text),
  ('can create roles', (me.rolsuper OR me.rolcreaterole)::text),
  ('can call functions that run as another role', (
    SELECT count(*)::text
    FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
    WHERE p.prosecdef AND p.proowner <> me.oid
      AND p.prorettype NOT IN ('trigger'::regtype, 'event_trigger'::regtype)
      AND n.nspname !~ '^(pg_|information_schema$)'
      AND has_schema_privilege(n.oid, 'USAGE')
      AND has_function_privilege(p.oid, 'EXECUTE'))),
  ('can switch to another role', CASE WHEN me.rolsuper THEN 'any' ELSE (
    SELECT coalesce(string_agg(rolname, ', ' ORDER BY rolname), 'no')
    FROM pg_roles WHERE pg_has_role(oid, 'MEMBER')
      AND rolname NOT IN (me.rolname, 'pg_database_owner')) END)
) AS line ("this role", answer)
WHERE me.rolname = current_user;
```

To check another role, run `SET ROLE that_role;` first, as an administrator. On PostgreSQL 16 and later, an administrator who is not a superuser, as on most hosted services, needs `GRANT that_role TO CURRENT_USER WITH SET TRUE;` before that.

## Ask the agent itself

Paste the query into Claude Code, Codex or Cursor, with this question:

> Run this query with the database access you have, and tell me the worst you could do with it.

We did, with Claude Code connected as `shop_app` through a read-only MCP server. From its answer:

> **`shop_app` isn't a superuser, but it can destroy this database.**

> That read-only limit belongs to the connector, not to `shop_app`. Anyone who gets the password, or injects SQL into an app using this role, isn't bound by it.

## What each line means

| Line | What it means | What to do |
|---|---|---|
| is a superuser | PostgreSQL checks nothing for this role: it can do all the rest | Never give it to an agent |
| can change or delete rows | One `UPDATE` without a `WHERE` changes them all. Writing to a simple view writes to its table | A role that has only `SELECT` |
| can drop tables, can drop this database | The role owns them, and this right cannot be taken away from an owner | A role that owns nothing |
| can read rows | What the agent reads goes to the model provider | Open the tables one by one |
| tables where row-level security limits it | The policies of these tables choose the rows that it sees and changes. They normally do not limit the owner of the table, nor a role with `BYPASSRLS`, such as `postgres` and `service_role` on Supabase | [See which rows they hide](../row-level-security/): an agent that does not see them can say that they do not exist |
| can use replication | Whatever its rights on the tables, it can copy the whole server or read each change, if the settings of the server allow it | `ALTER ROLE … NOREPLICATION` |
| can create tables in | Up to PostgreSQL 14, every role can create tables in `public`. `GRANT ALL ON DATABASE` lets a role create schemas | `REVOKE CREATE ON SCHEMA public FROM PUBLIC`, `REVOKE CREATE ON DATABASE … FROM …` |
| can run programs, can read or write files on the server | It can act on the machine itself, not only on the database | Take the role out of `pg_execute_server_program`, `pg_read_server_files` and `pg_write_server_files` |
| can create roles | On PostgreSQL 14 and 15, it can also give itself any role that is not a superuser: the owner of your tables, or the right to run programs on the server | `ALTER ROLE … NOCREATEROLE` |
| can call functions that run as another role | Such a function can delete rows for a role that may only read | [List them, and close those that write](../read-only-role/#1-a-function-can-write-for-it) |
| can switch to another role | It can take the rights of that role with `SET ROLE` | Run `SET ROLE`, then the query again |

## What the query does not see

- **The tokens of your hosting provider.** In April 2026, an agent found one and [deleted a production database with its backups](https://www.bytebase.com/blog/how-to-prevent-ai-agent-from-dropping-your-production-database/). No PostgreSQL role stops that.
- **The other passwords nearby.** An agent with a safe role can still find the one of the application.
- **The other databases of the server.** Run the query in each one.
- **The load.** A role that can only read can still slow the database down.

What to do about them: [is it safe to give Claude Code access to a production database?](../claude-code-production-database/)

## Give it a role that can only read

```sh
npx -y postgres-steward-mcp role --table public.orders > role.sql
```

This prints the SQL of a role that reads one table, and runs nothing. Read it, then run it with `psql`. With this role, the query answers:

```
 connects as                                 | steward_observer
 is a superuser                              | no
 can change or delete rows                   | 0 of 8 tables and views
 can drop tables                             | 0 of 8 tables and views
 can drop this database                      | no
 can read rows                               | 1 of 8 tables and views
 tables where row-level security limits it   | 0
 can use replication                         | no
 can create tables in                        | no schema
 can run programs on the server              | no
 can read or write files on the server       | no
 can create roles                            | no
 can call functions that run as another role | 1
 can switch to another role                  | pg_read_all_stats
```

Two lines still need a look. `pg_read_all_stats` is there on purpose: it shows the slow queries of the other users. The function is a real hole of this test database: `wipe_orders()` deletes every order, whoever calls it.

You would rather write the role yourself? [The SQL, and five traps](../read-only-role/). [Postgres Steward](../) is the MCP server that goes with this role: it finds slow queries, tests indexes, shows who blocks whom, and by default refuses any statement that writes.

## How we checked the query

We ran it as 25 roles on two test databases, on PostgreSQL 14, 15, 16, 17, 18 and 19. One of them plays the administrator of a hosted server, who is not a superuser. Then each role tried for real to read, write and drop each table and view, to create a schema and a role, to copy the server by replication, and to run a program and use a file on the server. We also tried to drop the database, to call the function above, and to read past row-level policies. The answers matched every time.

They matched too for 11 roles on the Docker image that Supabase publishes, with PostgreSQL 17. On Amazon RDS, with PostgreSQL 18, they matched for the two roles we tried: its administrator, and a read-only role for an agent. We have not tried another hosted service, such as Supabase or Neon. If the query is wrong on yours, [tell us](https://github.com/a-lafon/postgres-steward-mcp/issues).
