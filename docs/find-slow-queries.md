---
title: Find slow PostgreSQL queries with Claude Code
description: "Step by step: turn on pg_stat_statements, connect Claude Code with a role that can only read, ask for the slowest queries, and test an index without creating it."
---

# Find slow PostgreSQL queries with Claude Code

Ask Claude Code one question, and get the queries that cost your database the most, and the index that would help, if there is one. The index is tested without being created. Claude Code changes nothing: you run the final command.

The outputs below come from a made-up shop with 15 million orders, whose "My orders" page is slow. You can [run it on your machine](#try-it-on-the-made-up-shop).

## 1. Let PostgreSQL record its queries

The extension `pg_stat_statements` keeps, for each query, the number of calls and the time spent. Is it loaded?

```sql
SHOW shared_preload_libraries;
```

If it is not in the answer, add it to this line of `postgresql.conf`, next to the libraries already there, and restart PostgreSQL. On a managed service, look for it in the parameters of the database.

```
shared_preload_libraries = 'pg_stat_statements'
```

Then, in your database, as an administrator:

```sql
CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
CREATE EXTENSION IF NOT EXISTS hypopg;
```

`hypopg` is what tests an index without creating it. It is a separate package: `postgresql-17-hypopg` for PostgreSQL 17 on Debian and Ubuntu. Without it, you still get the slow queries and their plans.

The list starts empty. Let your application run through a busy day.

## 2. Create a role that can only read

```sh
npx -y postgres-steward-mcp role --table shop.orders > role.sql
psql -v ON_ERROR_STOP=1 -d app -f role.sql
psql -d app -c '\password steward_observer'
```

`role` prints the SQL and runs nothing, so read it first. The list of slow queries needs no table. A plan or an index needs the tables of the query.

You do not know them yet? Leave `--table` out, and run the first two lines again when you do. Open a table only if its rows may go to the model provider. [Why the role matters](../read-only-role/).

## 3. Connect Claude Code

```sh
npx -y postgres-steward-mcp setup
```

It asks for the URI of the database, with the role you just created. Give the address of the primary: [a read replica lists only its own queries](../read-replica/). Restart Claude Code. A plugin or a line of configuration [also works](../claude-code/).

## 4. Ask

> Find the slowest queries and suggest safe index improvements

Claude Code ranks the queries with `get_top_queries`, then calls `analyze_workload_indexes`. This tool takes the queries that ran at least 50 times and last 5 ms or more on average, tries indexes on them, and keeps those that lower the cost. For the shop, it recommends one:

```
#,cost_change,size,ddl
1,-100.0%,581 MB,"CREATE INDEX ON shop.orders (customer_id, created_at);"
```

You already know which query is slow? Paste it, and ask why it is slow and whether an index would help. Claude Code then reads its plan:

```
Total cost 563000.01, estimated rows 20
-> Parallel Seq Scan on shop.orders: 99.8% of cost, rows 186, filter: (orders.customer_id = 42)
   WARNING: sequential scan of ~15M rows returns ~186; an index on the filtered columns may help
```

PostgreSQL reads 15 million orders to find about 186. With the index, which does not exist yet:

```
With hypothetical indexes: total cost 563000.01 -> 80.94 (-100.0%)
```

## 5. Check before you create it

- **The cost is an estimate**, in the unit of PostgreSQL's planner. It says that the index would be used, not how many milliseconds you gain.
- **An index has a price.** It takes space, here 581 MB, and makes each write a little slower.
- **The statistics have an age.** The first line of `get_top_queries` gives the date they start from. An hour of traffic does not show the job that runs every night.

## 6. Create the index yourself

```sql
CREATE INDEX CONCURRENTLY ON shop.orders (customer_id, created_at);
```

With `CONCURRENTLY`, the application keeps writing while the index is built. The command cannot run inside a transaction. If it fails, it leaves an invalid index: drop it, then start again.

In the shop, the query took 994 to 1,169 ms on average before, and 0.84 to 1.02 ms after: three runs on 2026-12-23, PostgreSQL 17 in Docker on a laptop. Your gain depends on the size of the table.

## The same list, without an MCP server

```sql
SELECT calls,
       round(total_exec_time) AS total_ms,
       round(mean_exec_time::numeric, 1) AS mean_ms,
       left(query, 80) AS query
FROM pg_stat_statements
WHERE dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
ORDER BY total_exec_time DESC
LIMIT 10;
```

It sorts by total time on purpose: a query of 20 ms that runs a million times a day costs more than one of 10 seconds that runs twice. [An MCP server or psql?](../mcp-or-psql/)

## Try it on the made-up shop

You need Docker with about 6 GB of free space, and Node.js 18 or later.

```sh
git clone https://github.com/a-lafon/postgres-steward-mcp
cd postgres-steward-mcp
examples/slow-queries/demo.sh up
npx -y postgres-steward-mcp setup --name shop-demo \
  postgres://steward_observer:demo@127.0.0.1:15432/shop
```

Ask the question of step 4. To remove the shop, run `examples/slow-queries/demo.sh down`, then `claude mcp remove shop-demo`.
