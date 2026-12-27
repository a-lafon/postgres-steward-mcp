---
title: PostgreSQL skills for Claude Code, Codex and Cursor
description: "Four open-source agent skills for PostgreSQL: blocked database, index audit, slow query, migration review. How to install them, and what Claude Code answers."
---

# PostgreSQL skills for Claude Code, Codex and Cursor

A skill is a text file that tells an agent how to work: what to check first, what to conclude, and what to leave to you. The agent opens it by itself when your question matches.

These four answer questions you would take to a database administrator. They are open source, and work with [Postgres Steward](../), an MCP server that reads the database and does not write to it.

| You ask | The skill | You get |
|---|---|---|
| "Production is stuck, what is going on?" | [`pg-incident`](#production-is-stuck) | The session at the root, and the command to run |
| "Which indexes should we add or drop?" | [`pg-index-audit`](#which-indexes-to-add-which-to-drop) | Two lists, with the evidence for each index |
| "Why is this query slow?" | [`pg-slow-query`](#why-is-this-query-slow) | The cause, and the smallest fix |
| "Is this migration safe to run?" | [`pg-migration-review`](#is-this-migration-safe) | A verdict for each statement, and a safe version of the file |

None of them changes your database. The agent writes the command, and you run it.

## Install them

```sh
npx -y postgres-steward-mcp setup
```

It asks for the URI of the database: give it [a role that can only read](../read-only-role/). It then connects the clients it finds (Claude Code, Codex, GitHub Copilot CLI, Gemini CLI) and installs the four skills. Restart your client, and ask.

With Cursor, VS Code or another client that reads agent skills, [connect the server](../cursor/) first, then add the skills:

```sh
npx skills add a-lafon/postgres-steward-mcp
```

A skill is a set of instructions for your agent, so read one before you install it, wherever it comes from. Ours are four files: [`pg-incident`](https://github.com/a-lafon/postgres-steward-mcp/blob/main/skills/pg-incident/SKILL.md), [`pg-index-audit`](https://github.com/a-lafon/postgres-steward-mcp/blob/main/skills/pg-index-audit/SKILL.md), [`pg-slow-query`](https://github.com/a-lafon/postgres-steward-mcp/blob/main/skills/pg-slow-query/SKILL.md), [`pg-migration-review`](https://github.com/a-lafon/postgres-steward-mcp/blob/main/skills/pg-migration-review/SKILL.md).

## Production is stuck

A made-up shop, and a common accident. Someone changed an order in the admin panel, and the transaction was never closed. A migration waits for it, and six pages wait for the migration. We asked Claude Code:

> The shop is down: every page with orders hangs. What is going on?

It opened `pg-incident`, called one tool, `analyze_locks`, and answered. Shortened:

> **The shop hangs because a migration is stuck waiting for a lock, and every new read of `shop.orders` is queued behind it.** The migration is waiting on a transaction that the admin panel left open.

| Order | pid | Who | State | Query |
|---|---|---|---|---|
| Root | 426 | `admin-panel` | idle in transaction for 3m41s | `UPDATE shop.orders SET status = $1 …` |
| Waits on 426 | 435 | `migration` | waiting 3m21s | `ALTER TABLE shop.orders ADD COLUMN …` |
| Wait on 435 | 445 to 489 | `shop-web`, 6 sessions | waiting about 3m | `SELECT … FROM shop.orders …` |

> **Fix it now: cancel the migration.** The six reads don't conflict with the admin's `UPDATE`, only with the queued `ALTER TABLE`, and the admin's change isn't rolled back.

```sql
SELECT pg_cancel_backend(pid) FROM pg_stat_activity
WHERE pid = 435 AND xact_start = '2026-12-27 19:30:08.828211+00'
  AND backend_type = 'client backend';
```

We ran it: the six pages came back at once. The command holds the start time of the transaction, so it does nothing if that transaction is already over, even if another session has taken the number 435 since.

Claude Code then gave the command that ends the session of the admin panel, and two settings so that it does not happen again: `lock_timeout` for the migrations, `idle_in_transaction_session_timeout` for the admin panel.

## Which indexes to add, which to drop

Another copy of the shop, with 1 million orders and a few mistakes in its indexes. We asked Claude Code:

> Which indexes should we add or drop on this database?

It opened `pg-index-audit`, and answered. Shortened:

| | Index | Evidence |
|---|---|---|
| **Add** | `(status, created_at)`, about 39 MB | It serves the query that takes 86% of total execution time. The planner's estimated cost falls from 51,952 to 5,653 |
| **Drop** | `orders_customer_idx (customer_id)` | Duplicate: `orders_customer_created_idx (customer_id, created_at)` starts with the same column |
| **Drop** | `orders_total_key`, unique | Invalid, so queries can't use it. Don't rebuild it as it is: 50,000 values are duplicated, so a unique build would fail |
| **Watch** | `orders_items_idx`, 36 MB | 0 scans, but the statistics are too recent to show it is unused |

An index that nothing has read is not always useless. Here the statistics were a few minutes old, and a monthly report would not show in them: hence the last line. Claude Code also kept two other indexes that had no scan, because they enforce a primary key and a unique constraint.

It gave each command with `CONCURRENTLY`, so that the application keeps writing. We ran the first three, and PostgreSQL uses the new index.

Both answers come from Claude Code with `claude-sonnet-5-6`, on 2026-12-27, on PostgreSQL 18. Yours will be worded differently.

## Why is this query slow?

Paste the query. The agent reads its plan, finds the step that costs the most, and tries the smallest fix: a rewrite, fresh statistics, or one index. It tests the index before anyone creates it. On a made-up shop with 15 million orders:

```
With hypothetical indexes: total cost 563000.01 -> 80.94 (-100.0%)
```

You do not know which query to paste? [Find slow PostgreSQL queries with Claude Code](../find-slow-queries/) starts from the list.

## Is this migration safe?

Give the file. The agent looks up what each statement locks, how large each table is, and which open transactions would hold the migration back. Then it writes a safe version.

[Is this PostgreSQL migration safe to run in production?](../postgres-migration-locks/) has a full answer, and what each statement stops, measured on PostgreSQL 14 to 19.

## Questions

### Do I need them?

Not always. We asked the same two questions without the skills, and Claude Code reached the same conclusions: the tools of the server already name the session at the root and the duplicate index. A skill sets the method, so that you get the same checks every time, whoever asks.

### Do they work without the MCP server?

No. A skill has no access to the database of its own: it says which tool to call, and what to make of the answer. Without the server, the agent says so and stops. [An MCP server or psql?](../mcp-or-psql/)

### Does the database need an extension?

`pg-incident` and `pg-migration-review` need none. The other two rank your queries with `pg_stat_statements` and test an index with `hypopg`. When one is missing, the server gives the line that installs it, and the rest still works.

### Are there other PostgreSQL skills?

Yes. Ours start from what your database is doing now. For rules on writing SQL and designing tables, look at these two:

- [`supabase-postgres-best-practices`](https://github.com/supabase/agent-skills), by Supabase, for PostgreSQL running anywhere
- [`pg-aiguide`](https://github.com/timescale/pg-aiguide), by TigerData, the makers of TimescaleDB, with a search in the PostgreSQL documentation

### Can I change them?

Yes. Copy one into the `.claude/skills` folder of your repository and add your own rules: the hours when nobody may touch the database, the tables that a migration must not lock. The license is MIT.
