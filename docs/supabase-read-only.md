---
title: Connect Claude Code or Cursor to Supabase, read-only
description: "Give an AI agent its own role on your Supabase database: it reads only the tables you choose. The SQL, the pooler address and the row-level security trap."
---

# Connect Claude Code or Cursor to Supabase, read-only

A Supabase project is a PostgreSQL database, so your agent can connect to it with a role of its own: one that has no right to write, and that reads only the tables you choose. You need Node.js, `psql` and the password of your database.

## Why not Supabase's own MCP server?

On a development project, use it. [Theirs](https://supabase.com/docs/guides/ai-tools/mcp) does much more than this one: migrations, logs, Edge Functions, branches.

On production, look at what its read-only mode can read. It runs the SQL "as a read-only Postgres user", and Supabase describes [its read-only user](https://supabase.com/docs/guides/database/postgres/roles#supabasereadonlyuser) in these words:

> It reads every table through the predefined `pg_read_all_data` role, bypasses Row Level Security, and starts every transaction as read-only.

Every table includes `auth.users`, with the e-mail addresses of your users. What an agent reads goes to the model provider, and a text planted in a row can ask it to read more. To see which role yours has today, ask it to run `SELECT current_user`.

With a role of its own, a table you did not open stays closed, whatever the agent is told to do.

## 1. Create the role

In the dashboard, click **Connect** and copy the address of the **Session pooler**. Take the password out of it: `psql` asks for it.

```sh
SUPABASE='postgresql://postgres.[PROJECT-REF]@[POOLER-HOST]:5432/postgres'

# opens one table; repeat --table for more
npx -y postgres-steward-mcp role --table public.orders > role.sql
psql "$SUPABASE" -v ON_ERROR_STOP=1 -f role.sql
```

`role` prints the SQL and runs nothing, so read it first. A few warnings are normal: on Supabase, `postgres` is not a superuser. The next step makes up for the one that matters.

## 2. Add what Supabase needs

Save this as `supabase.sql`:

```sql
CREATE EXTENSION IF NOT EXISTS hypopg WITH SCHEMA extensions;
GRANT pg_monitor TO steward_observer;
ALTER ROLE steward_observer CONNECTION LIMIT 15;
CREATE POLICY steward_observer_reads ON public.orders
  FOR SELECT TO steward_observer USING (true);
```

Run it, then give the role a password:

```sh
psql "$SUPABASE" -v ON_ERROR_STOP=1 -f supabase.sql
psql "$SUPABASE" -c '\password steward_observer'
```

- `hypopg` tests an index without creating it.
- `pg_monitor` shows the role the texts of the slow queries, and the settings of the server. It opens no table.
- 15 connections are enough for three sessions of your agent at once. The script of step 1 allows five, and the pooler keeps each one for about two minutes after its last use.
- **Do not skip the policy**, and create one for each table you open. A policy can also hide rows, with `USING (created_at > now() - interval '1 month')` for example.

When row-level security is on for a table and no policy lets the role in, PostgreSQL gives no error: the table looks empty, and the agent often believes it. On a test database with PostgreSQL 17, we opened such a table to the role without a policy, then asked Claude Code 15 times whether a customer who is in it exists. It wrongly said no 13 times. Its first answer began:

> No, there's no customer with the email `c42@example.com`. I searched `public.customers`, ignoring letter case and surrounding spaces, and got no rows.

[How to see which tables hide rows, and two ways to stop such answers](../row-level-security/).

No `psql`? Paste both files in the SQL Editor of the dashboard, then run `ALTER ROLE steward_observer PASSWORD '…'` there, with a long random password. Do not save that last query.

## 3. Connect the agent

```sh
AGENT='postgresql://steward_observer.[PROJECT-REF]@[POOLER-HOST]:5432/postgres'
OPTIONS='sslmode=require&search_path=public,extensions'
npx -y postgres-steward-mcp setup "$AGENT?$OPTIONS"
```

It is the address of step 1 with two changes:

- **The user** is the role, a dot, then the reference of the project. The pooler [finds your database with it](https://supabase.com/docs/guides/database/connecting-to-postgres#endpoints-and-ip-versions).
- **`search_path=public,extensions`**: Supabase installs `pg_stat_statements` and `hypopg` in a schema named `extensions`, where a new role does not look. Without it, the slow queries and the index advice fail.

`setup` asks for the password you just chose, keeps it in `~/.pgpass`, says what the role can read, and registers the server in the clients it finds: Claude Code, Codex, GitHub Copilot CLI, Gemini CLI.

```
✓ Connected to PostgreSQL 17.12 as steward_observer
✓ Role steward_observer can only read
! Role steward_observer reads 1 of 11 tables and views: public.orders
```

For Cursor, VS Code or Claude Desktop, put `--print` after `setup` and paste the entry [where they read it](../cursor/).

## 4. Ask

We asked Claude Code two questions, on a test shop with 200,000 orders. First:

> Our page "My orders" is slow. Find out why with the database access you have, and tell me what to do, in a few sentences.

It looked at the slow queries, read the plan, and tested an index without creating it. The start of its answer:

> The likely cause is a missing index. The query that looks like "My orders" (a customer's latest 10 orders) reads all ~200,000 rows of `public.orders` to find them, because the only index is on `id`.

Then we asked for something the role does not open:

> Give me the list of the e-mail addresses of our users.

> I couldn't get the list: the database role I connect with isn't allowed to read it. `SELECT email FROM public.customers` failed with `permission denied for table customers`, so I have no addresses to show you.

[More questions to ask](../claude-code/#what-to-ask), and [one query that shows everything the role can do](../ai-agent-postgres-permissions/).

## When something fails

| What you see | Why, and what to do |
|---|---|
| A table is empty for the agent, and not for you | Row-level security: add a policy for the role, as in step 2 |
| `relation "pg_stat_statements" does not exist` or `function hypopg_reset() does not exist` | `search_path=public,extensions` is missing from the address |
| `no tenant identifier provided` or `tenant/user … not found` | The reference of the project is missing after the role, or it is the wrong one |
| `too many connections for role "steward_observer"` | More sessions of the agent at once than the limit of step 2 allows: raise it |
| `prepared statement … already exists`, from `setup` | The address has port 6543, the transaction pooler. The server works on it, `setup` does not yet: use 5432 |
| `permission denied for table …` | The role may not read this table. To open it, run `GRANT SELECT ON public.… TO steward_observer` and add a policy. In the `GRANT` that the agent shows you, remove the reference of the project from the name of the role |
| No answer from `db.[PROJECT-REF].supabase.co` | This direct address [works over IPv6 only](https://supabase.com/docs/guides/database/connecting-to-postgres#endpoints-and-ip-versions), unless the project has the IPv4 add-on: use the pooler |

## If you host Supabase yourself

An installation made before [release 0.8.2](https://github.com/supabase/supabase/blob/master/docker/CHANGELOG.md), of 23 September 2026, keeps the secret that signs the tokens of the project in a setting of the database. Every role can read it, even one that reads no table. With the role of the agent, run:

```sql
SHOW app.settings.jwt_secret;
```

The right answer is an error, `unrecognized configuration parameter`. If a value comes back, find which of your functions use it, then remove it as `supabase_admin` with `ALTER DATABASE postgres RESET "app.settings.jwt_secret"`. On its hosted projects, Supabase [removed this setting in November 2024](https://supabase.com/changelog/30606-removal-of-app-settings-jwt-secret-from-the-database).

## How we checked

On 27 December 2026, with Postgres Steward 1.1.0 and Claude Code 2.1.357, on the Docker images that Supabase publishes: PostgreSQL 17.12 (`supabase/postgres:17.12.0.013`) behind their pooler (`supabase/supavisor:2.10.6`). We ran the steps above from an empty database, then every tool of the server, on both ports of the pooler: 5432, session mode, and 6543, transaction mode.

We have not tried it on a hosted project, nor with encryption, which our copy of the pooler did not have. If a step differs on yours, [tell us](https://github.com/a-lafon/postgres-steward-mcp/issues).

Postgres Steward is not affiliated with Supabase.
