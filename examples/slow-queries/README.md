# A slow "My orders" page

A made-up online shop has 100,000 customers and 15 million orders. Its "My orders" page shows the latest orders of one customer, and it is slow: PostgreSQL reads the whole orders table each time, because no index leads to the orders of one customer.

## Try it

You need Docker with about 6 GB of free space, Node.js 18 or later, `jq`, and Claude Code or Codex.

1. From a checkout of this repository, start the shop, which takes about three minutes. It listens on `127.0.0.1:15432`, and nothing in it is real.

   ```sh
   examples/slow-queries/demo.sh up
   ```

2. Connect your agent to it. This also installs the [skills](../../README.md#skills).

   ```sh
   npx -y postgres-steward-mcp setup --name shop-demo postgres://steward_observer:demo@127.0.0.1:15432/shop
   ```

3. Ask:

   > Find the slowest queries and suggest safe index improvements

The answer should name the query on `shop.orders` and give this command, with an index name of its choice:

```sql
CREATE INDEX CONCURRENTLY ON shop.orders (customer_id, created_at);
```

## Why "safe"

- The index is tested as a hypothetical one: PostgreSQL estimates the gain and nothing is created.
- The agent's role can read `shop.orders` and cannot write. It cannot read `shop.customers`, which holds the email addresses.
- A person runs the command. `CONCURRENTLY` lets the shop keep taking orders while the index is built.

An index is not free: this one takes about 580 MB and makes each new order slightly slower to write.

## Measure it

```sh
examples/slow-queries/demo.sh bench   # creates the index and times the same 60 page views before and after
examples/slow-queries/demo.sh down    # removes the container
```

To disconnect your agent from the demo afterwards: `claude mcp remove shop-demo` or `codex mcp remove shop-demo`.

No AI model takes part: the script asks the server's `analyze_workload_indexes` tool, creates the index it recommends and prints the timings of `pgbench`.

Average time per query with four customers on the site at once, lowest and highest of three runs on 2026-12-23 (PostgreSQL 17.12 in Docker, Apple M1 Pro, 16 GB):

| Query | Before | After |
|---|---|---|
| Latest orders of one customer | 994 to 1,169 ms | 0.84 to 1.02 ms |
| Login by email, which already had its index | 0.73 to 0.78 ms | 0.49 to 0.59 ms |

The login query did not change: its difference shows how much these small numbers vary. The gain depends on the size of the table, so expect other numbers on your database. The video in the [main README](../../README.md#example-a-slow-my-orders-page) shows 1.98 s and 0.014 s: DBeaver timed one run of each, with three other customers on the site before the index, while the screen was being recorded.

The server itself adds about 2 ms to each tool call (1.7 to 1.9 ms over five runs of 1,000 calls, same machine, database in Docker), measured from the repository root on the [test fixture](../../CONTRIBUTING.md#commands):

```sh
go test -tags integration -run '^$' -bench BenchmarkCall -benchtime 1000x -count 5 ./internal/db
```
