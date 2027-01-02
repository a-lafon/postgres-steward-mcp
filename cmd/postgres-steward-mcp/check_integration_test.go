//go:build integration

package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testpg"
)

func TestCheck(t *testing.T) {
	dsn := testpg.Fresh(t, "CREATE EXTENSION pg_stat_statements", "CREATE EXTENSION hypopg",
		"CREATE TABLE orders AS SELECT i AS id, i % 5000 AS customer_id, repeat('x', 200) AS items FROM generate_series(1, 300000) i",
		"CREATE TABLE customers (email text)", "GRANT SELECT ON orders TO pgdba_ro", "ANALYZE orders",
		"SELECT pg_stat_statements_reset(0, oid, 0) FROM pg_database WHERE datname = current_database()")
	admin := testpg.Conn(t, testpg.As(dsn, "postgres"))
	testpg.Exec(t, admin, "SET max_parallel_workers_per_gather = 0") // slow enough to be in the workload
	testpg.Exec(t, admin, slices.Repeat([]string{"SELECT * FROM orders WHERE customer_id = 42"}, 60)...)

	got := finish(t, "check", "--tools=schema", dsn)
	test.Equal(t, got.code, 0)
	test.Equal(t, got.stderr, "")
	test.Match(t, got.stdout, `\A== What this role can do
role pgdba_ro: reads 1 of \d+ tables and views: public.orders
role pgdba_ro: writes to no table or view

== Health
index        (.*\n)+
== Queries that took the most time
-- by total_time, .*
calls,total_ms,mean_ms,rows,query
60,[\d.]+,[\d.]+,3600,SELECT \* FROM orders WHERE customer_id = \$1
(.*\n)+-- 3 rows, .*

== Indexes that would help
Workload cost .*
#,cost_change,size,ddl
1,-\d.*CREATE INDEX ON public.orders \(customer_id\);"?
(.*\n)+-- On a table in use, write CREATE INDEX CONCURRENTLY: .*\n\z`)
	test.Lacks(t, got.stdout, "Change limit", "call tool=")

	test.Match(t, finish(t, "check", testpg.As(dsn, "postgres")).stdout,
		`^WARNING: role postgres: is a superuser; `, `^WARNING: role postgres: can write to \d+ table\(s\) or view\(s\), .*public\.customers`)
	test.Lacks(t, finish(t, "check", testpg.As(dsn, "postgres")).stdout, "writes to no table")
}

// A missing extension costs its part only.
func TestCheckWithoutExtensions(t *testing.T) {
	got := finish(t, "check", testpg.Fresh(t))
	test.Equal(t, got.code, 0)
	test.Match(t, got.stdout, `^== Health\nindex `, `^ERROR: pg_stat_statements is not installed in this database: `,
		`^ERROR: index analysis needs the hypopg extension: `)
	test.Lacks(t, got.stdout, "CONCURRENTLY")
}

// A failure is on stderr with what the password command wrote, and never shows the password.
func TestCheckWithoutDatabase(t *testing.T) {
	got := finish(t, "check", login(testpg.RO(t), "pgdba_ro", "wrongpw-xyz-123"))
	test.Equal(t, got.code, 1)
	test.Equal(t, got.stdout, "")
	test.Match(t, got.stderr, `\AERROR: cannot connect to the database: `)
	test.Lacks(t, got.stderr, "wrongpw-xyz-123")

	got = finish(t, "check", "--password-command=echo detail >&2; exit 3", "postgres://u@localhost:1/d?sslmode=require")
	test.Equal(t, got.code, 1)
	test.Match(t, got.stderr, `\Apassword command: detail\nERROR: cannot connect to the database: the password command failed`)

	test.Equal(t, finish(t, "check"), result{2, "", "error: no database URI: pass it as an argument or set DATABASE_URI\n"})
}

// The names and the queries belong to other roles: none may add a part to the output, nor send a command to the terminal.
func TestCheckShowsNoControlCharacter(t *testing.T) {
	const forged = "x\n== Health\nindex        OK\x1b[31m\u009b32m"
	dsn := testpg.Fresh(t, "CREATE EXTENSION pg_stat_statements", `CREATE TABLE "`+forged+`" (i int)`, `GRANT SELECT ON "`+forged+`" TO pgdba_ro`,
		"SELECT pg_stat_statements_reset(0, oid, 0) FROM pg_database WHERE datname = current_database()",
		`SELECT pg_sleep(1) AS "`+forged+`"`)
	got := finish(t, "check", dsn).stdout
	test.Equal(t, strings.Count(got, "\n== Health\n"), 1)
	test.Lacks(t, got, "\x1b", "\u009b")
	test.Match(t, got, `^role pgdba_ro: reads 1 of .*x\x{FFFD}== Health`, `^1,1\d\d\d.*pg_sleep`)
}
