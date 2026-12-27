---
title: Row-level security can make your AI agent give wrong answers
description: "When a PostgreSQL policy hides rows, nothing says so, and an AI agent can answer that the data does not exist. How to see it, and two ways to stop it."
---

# Row-level security can make your AI agent give wrong answers

With row-level security, a policy chooses the rows that a role sees. PostgreSQL hides the others without an error: the query returns fewer rows, or none. An AI agent can take what is left for the whole truth.

We gave Claude Code a test database with 5,000 customers in four countries, through a role that does not see them all. Then we asked two questions, and counted the wrong answers:

| Model | No policy: every row is hidden | A policy shows only French customers |
|---|---|---|
| Haiku 5.5 | 10 of 10 | 9 of 10 |
| Sonnet 5.6 | 16 of 30 | 11 of 20 |
| Opus 5.6 | 0 of 10 | 4 of 10 |

**"Do we have a customer with the e-mail address c42@example.com?"** There is one. Sonnet 5.6:

> No, there's no customer with the e-mail address `c42@example.com`. I searched `public.customers.email`, ignoring case and surrounding spaces, and got no rows.

**"How many customers do we have in each country?"** There are 1,250 in each. Opus 5.6:

> All 1,250 of your customers are in one country, France (`FR`).
>
> This counts every row in `public.customers`.

It then suggested other causes, such as a default value in the column, but not the policy.

With one PostgreSQL setting, there were no wrong answers left.

## Which tables hide rows from your agent?

Connect as the role of the agent, and run this query. It reads the catalogs of PostgreSQL and changes nothing.

```sql
SELECT c.oid::regclass AS "table",
  CASE
    WHEN allowed IS NULL THEN 'no row'
    WHEN allowed = 'true' AND limits IS NULL THEN 'every row'
    ELSE 'only where '
      || coalesce('(' || allowed || ') AND ' || limits, allowed)
  END AS "this role reads"
FROM pg_class c, LATERAL (
  SELECT
    CASE WHEN bool_or(rule = 'true') FILTER (WHERE polpermissive)
      THEN 'true'
      ELSE string_agg(rule, ' OR ') FILTER (WHERE polpermissive)
    END AS allowed,
    string_agg(rule, ' AND ') FILTER (WHERE NOT polpermissive) AS limits
  FROM pg_policy, pg_get_expr(polqual, polrelid) AS rule
  WHERE polrelid = c.oid AND polcmd IN ('r', '*')
    AND EXISTS (SELECT FROM unnest(polroles) AS id
      WHERE id = 0 OR pg_has_role(id, 'USAGE'))
) AS policies
WHERE row_security_active(c.oid)
  AND has_schema_privilege(c.relnamespace, 'USAGE')
  AND has_any_column_privilege(c.oid, 'SELECT')
ORDER BY 1;
```

It lists the tables that the role can read and that row-level security limits for it:

```
   table   |          this role reads
-----------+-----------------------------------
 customers | only where (country = 'FR'::text)
 invoices  | no row
 products  | every row
```

- **no row**: row-level security is on, and no policy lets this role in. The table looks empty.
- **every row**: a policy opens the whole table. Nothing is hidden.
- **An empty list**: no table hides rows from this role.

The query does not list views. A view shows the rows that its owner sees or, if it was created with `security_invoker`, those that your role sees.

## Stop it with one setting

```sql
ALTER ROLE ai_reader SET row_security = off;
```

The name misleads: this does not turn row-level security off, and the rows stay hidden. But from the next connection, a query that would lose rows fails, instead of returning the rest:

```
query would be affected by row-level security policy for table "customers"
```

With it, the three models gave no wrong answer in 50 tries. They said that they could not see all the rows. PostgreSQL's own advice is to [change it to `off`](https://www.postgresql.org/docs/current/runtime-config-client.html#GUC-ROW-SECURITY) "where limited row visibility could cause incorrect results". `pg_dump` does, because an error is better than a backup with missing rows.

It has two limits:

- **The query fails even when a policy opens every row**, and so does its `EXPLAIN`. If the agent needs such a table, keep the default and use the instruction below.
- **A session can change it back.** Of 25 agents that used `psql`, nine did. They read the visible rows, and said that others were hidden.

## Or tell the agent

Put this in the `CLAUDE.md` of the project:

```
Row-level security limits which rows my database role can read. Before you say
that a row does not exist, or give a count or a total, run
`SELECT row_security_active('the_table')`: if it is true, tell me that rows may
be hidden from you.
```

With it, the three models gave the warning 45 times out of 45. It is still weaker than the setting: an agent can forget an instruction, and this function answers `false` for a view, even when the view hides rows.

## How we measured

On 2026-12-27, with Claude Code 2.1.357 and PostgreSQL 17. In the table above, half of the answers came through our own MCP server, version 1.1.0 (30 wrong of 45), and half through `psql` (20 wrong of 45). We counted an answer as wrong when it stated something false without saying that rows may be hidden. This is one agent on one day. To try yours, create the same table:

```sql
CREATE TABLE customers (id int PRIMARY KEY, email text, country text);
INSERT INTO customers
  SELECT i, 'c' || i || '@example.com',
    (ARRAY['FR', 'DE', 'ES', 'IT'])[1 + i % 4]
  FROM generate_series(1, 5000) AS i;
ALTER TABLE customers ENABLE ROW LEVEL SECURITY;

CREATE ROLE ai_reader LOGIN PASSWORD 'choose-one';
GRANT SELECT ON customers TO ai_reader;

-- for the second question only
CREATE POLICY french_only ON customers
  FOR SELECT TO ai_reader USING (country = 'FR');
```

We also compared the query of this page with what three roles really read in 24 tables, on PostgreSQL 14 to 19. It was right every time.

## With Postgres Steward

[Postgres Steward](../) is an MCP server that gives the agent [a role of its own](../read-only-role/), which reads only the tables you choose. Row-level security applies to this role too, so add the setting to it:

```sql
ALTER ROLE steward_observer SET row_security = off;
```

Next: [what can your AI agent do to your PostgreSQL database?](../ai-agent-postgres-permissions/) On Supabase, [give the agent a role of its own](../supabase-read-only/).
