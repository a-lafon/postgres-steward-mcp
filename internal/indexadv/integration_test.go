//go:build integration

package indexadv

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testmcp"
	"github.com/a-lafon/postgres-steward-mcp/internal/testpg"
)

const eventsQuery = "SELECT * FROM events WHERE account_id = 42 ORDER BY created_at DESC LIMIT 20"

func TestAdvice(t *testing.T) {
	c := testmcp.New(t, Register, testpg.RO(t))
	const eventsIndex = `Workload cost <n> → <n> (-9<n>%), 1 index, +<size>, <ms>
#,cost_change,size,ddl
1,-9<n>%,<size>,"CREATE INDEX ON public.events (account_id, created_at);"
Per query: Q1 -9<n>%
`
	const both = `{"queries":["` + eventsQuery + `","SELECT * FROM orders WHERE status = 'pending' AND account_id = 7 ORDER BY created_at"]}`
	for args, want := range map[string]string{
		`{"queries":["` + eventsQuery + `"]}`: eventsIndex,
		// Priced on its generic plan, not on NULL values folded into the plan.
		`{"queries":["SELECT * FROM events WHERE account_id = $1 ORDER BY created_at DESC LIMIT $2"]}`: eventsIndex,
		both: `Workload cost <n> → <n> (-9<n>%), 2 indexes, +<size>, <ms>
#,cost_change,size,ddl
1,-<n>%,<size>,"CREATE INDEX ON public.events (account_id, created_at);"
2,-<n>%,<size>,"CREATE INDEX ON public.orders (status, account_id, created_at);"
Per query: Q1 -9<n>%, Q2 -9<n>%
`,
		// The index on both columns serves the range and the ORDER BY as well as the equality, at a cost the one on
		// account_id alone nearly matches.
		`{"queries":["SELECT count(*) FROM events WHERE created_at < now() - interval '30 days'",
			"SELECT count(*) FROM public.events WHERE account_id = 42 AND created_at > '2025-02-01'::timestamptz",
			"SELECT id, kind FROM public.events WHERE account_id = 42 AND created_at < '2025-02-01'::timestamptz ORDER BY created_at DESC LIMIT 20"
		]}`: `Workload cost <n> → <n> (-<n>%), 1 index, +<size>, <ms>
#,cost_change,size,ddl
1,-<n>%,<size>,"CREATE INDEX ON public.events (account_id, created_at);"
Per query: Q1 0.0% (unchanged), Q2 -9<n>%, Q3 -9<n>%
`,
		`{"queries":["SELECT * FROM events WHERE id = 42"]}`: `No index recommendation: no candidate lowers the workload cost by at least 10%.
Workload cost <n> (1 query, 0 candidates evaluated), <ms>
`,
		`{"queries":["` + eventsQuery + `"],"max_index_size_mb":1}`: `No index recommendation: no candidate lowers the workload cost by at least 10%.
Workload cost <n> (1 query, 3 candidates evaluated), <ms>
`,
	} {
		test.Like(t, c.OK(t, "analyze_query_indexes", args), want, args)
	}
	// The forms in which pg_stat_statements writes a typed literal, and a parameter beyond $9.
	params := c.OK(t, "analyze_query_indexes", `{"queries":["SELECT count(*) FROM events WHERE created_at < now() - interval $1",
		"SELECT count(*) FROM events WHERE created_at < now() - interval $1 day to second",
		"SELECT count(*) FROM events WHERE created_at < now() - interval $1 second(3)",
		"SELECT count(*) FROM events WHERE created_at < timestamp with time zone $1 AND id < int4 $2 AND id > numeric(9,2) $3",
		"SELECT * FROM events WHERE id IN ($1,$2,$3,$4,$5,$6,$7,$8,$9) AND account_id = $10 AND kind = $11 AND created_at > $12"]}`)
	test.Contains(t, params, "Workload cost ")
	test.Lacks(t, params, "Skipped: ")

	duration := regexp.MustCompile(`, [\d.]+ m?s\n`)
	first, second := c.OK(t, "analyze_query_indexes", both), c.OK(t, "analyze_query_indexes", both)
	test.Equal(t, duration.ReplaceAllString(first, ""), duration.ReplaceAllString(second, ""), "a second call")

	test.Swap(t, &timeBudget, time.Millisecond)
	test.Like(t, c.OK(t, "analyze_query_indexes", both), `No index recommendation: the time budget ended the search before every candidate was evaluated.
Workload cost <n> (2 queries, 10 candidates evaluated), <ms>
Stopped at the 30 s time budget: recommendations may be incomplete.
`)
}

// A query that cannot be analyzed is named with the reason, and the others are analyzed. One that only reads the
// catalogs is dropped without a word.
func TestSkipped(t *testing.T) {
	dsn := testpg.Fresh(t,
		"CREATE EXTENSION hypopg",
		"CREATE TABLE t (x int, k text, long text, area box)", "CREATE INDEX ON t (x)", "GRANT SELECT ON t TO pgdba_ro",
		"INSERT INTO t SELECT i, 'k', repeat('x', 100) FROM generate_series(1, 100) i", "ANALYZE t",
		"CREATE SCHEMA closed", "CREATE TABLE closed.t (id int)",
		"CREATE FUNCTION closed.f(int) RETURNS int LANGUAGE sql STABLE AS 'SELECT $1'",
		"CREATE FUNCTION peek() RETURNS text LANGUAGE sql STABLE SECURITY DEFINER AS $$ SELECT 'secret'::text $$")
	var queries, skipped []string
	for i, q := range []struct{ sql, reason string }{
		{"WITH c AS (SELECT * FROM t WHERE x = 1 AND k = 'k' AND long = 'x' AND area = '(1,1),(0,0)') SELECT * FROM c", ""},
		{"DELETE FROM t", "restricted mode: DELETE statements are not allowed (allowed: SELECT, VALUES, TABLE, WITH, EXPLAIN, SHOW)"},
		{"SELECT 1; SELECT 2", "restricted mode: only one statement per call is allowed"},
		{"SELEC", `syntax error: syntax error at or near "SELEC" (position 1)`},
		{"SELECT * FROM pg_class WHERE relname = 'x'", ""},
		{"SELECT * FROM closed.t WHERE id = 1", "permission denied for schema closed"},
		{"SELECT closed.f(x) FROM t WHERE k = 'k'", "permission denied for schema closed"},
		// Planning folds a STABLE call: it is refused before any EXPLAIN, so that no error message carries its result.
		{"SELECT * FROM t WHERE x = peek()::int", "restricted mode: peek() is SECURITY DEFINER, so it runs with the rights of its owner, " +
			"not those of the server's role; pass --allow-function peek to call it anyway"},
		{"SELECT * FROM t JOIN pg_stat_activity ON pid = x", "restricted mode: pg_stat_activity is not allowed, since query texts carry the values " +
			"of other sessions; analyze_locks shows the lock waits and open transactions with literals and comments erased from …[+52 chars]"},
		{"SHOW work_mem", "not a single SELECT"},
	} {
		queries = append(queries, q.sql)
		if q.reason != "" {
			skipped = append(skipped, fmt.Sprintf("Q%d (%s)", i+1, q.reason))
		}
	}
	// Six candidates: neither the column that has an index nor the one of long texts gets one of its own. hypopg cannot
	// create the four on the box, a type without btree support, which does not end the analysis.
	test.Like(t, testmcp.New(t, Register, dsn).OK(t, "analyze_query_indexes", map[string]any{"queries": queries}),
		"No index recommendation: no candidate lowers the workload cost by at least 10%.\n"+
			"Workload cost <n> (1 query, 6 candidates evaluated), <ms>\nSkipped: "+strings.Join(skipped, "; ")+"\n")
	test.Equal(t, testmcp.New(t, Register, "--access-mode=unrestricted", dsn).OK(t, "analyze_query_indexes",
		`{"queries":["DELETE FROM t","SELECT 1; SELECT 2","SELEC","WITH x AS (SELECT 1) SELECT * FROM x","SELECT * FROM t NATURAL JOIN t u"]}`),
		"No index recommendation: the queries have no column in WHERE, JOIN, HAVING or ORDER BY that an index could serve.\n"+
			`Skipped: Q1 (not a single SELECT); Q2 (not a single SELECT); Q3 (syntax error: syntax error at or near "SELEC" (position 1)); `+
			"Q5 (the columns of a NATURAL JOIN are not known: name them with USING or ON)\n")
}

// Each step repairs what the call before complained about.
func TestRequirements(t *testing.T) {
	name := testpg.TempDB(t)
	admin := testpg.Conn(t, testpg.DSN(testpg.Admin(t), name))
	testpg.Exec(t, admin,
		`CREATE SCHEMA "S"`, `GRANT USAGE ON SCHEMA "S" TO pgdba_ro`,
		`CREATE TABLE "S"."Tiny" (id int, "K" int) WITH (autovacuum_enabled = false)`,
		`INSERT INTO "S"."Tiny" SELECT i, i FROM generate_series(1, 2000) i`,
		"CREATE TABLE p (id int, k int, pad text) PARTITION BY RANGE (id)",
		"CREATE TABLE p1 PARTITION OF p FOR VALUES FROM (1) TO (100001) WITH (autovacuum_enabled = false)",
		"CREATE TABLE p2 PARTITION OF p FOR VALUES FROM (100001) TO (200001) WITH (autovacuum_enabled = false)",
		"INSERT INTO p SELECT i, i % 50000, repeat('x', 50) FROM generate_series(1, 200000) i",
		`GRANT SELECT ON ALL TABLES IN SCHEMA public, "S" TO pgdba_ro`)
	const queries, workload = "analyze_query_indexes", "analyze_workload_indexes"
	noHypopg := fmt.Sprintf("ERROR: index analysis needs the hypopg extension: run CREATE EXTENSION hypopg (the server needs the postgresql-%d-hypopg package)",
		testpg.Get[int](t, admin, "SELECT current_setting('server_version_num')::int / 10000"))
	for _, step := range []struct{ repair, tool, want string }{
		{"SELECT", queries, noHypopg},
		{"SELECT", workload, noHypopg},
		{"CREATE SCHEMA ext; CREATE EXTENSION hypopg SCHEMA ext", queries, "ERROR: tables never analyzed: S.Tiny, public.p; run ANALYZE on them first"},
		// Autovacuum analyzes the partitions of a table, never the table itself: a single one is enough. As hypopg is
		// out of the search_path, its reset fails and aborts the transaction: not a candidate that brings nothing.
		{`ANALYZE p2; ANALYZE "S"."Tiny"`, queries, "ERROR: function hypopg_reset() does not exist (SQLSTATE 42883)"},
		// The second index halves the cost of its query, but lowers the one of the workload by less than 1%.
		{"ALTER EXTENSION hypopg SET SCHEMA public", queries, `Workload cost <n> → <n> (-<n>%), 1 index, +<size>, <ms>
#,cost_change,size,ddl
1,-<n>%,<size>,CREATE INDEX ON public.p (k);
Per query: Q1 -<n>%, Q2 0.0% (unchanged)
Not recommended, small workload share: CREATE INDEX ON "S"."Tiny" ("K"); Q2 -<n>%, workload -0.<n>%, <size>
`},
		{"SELECT", workload, "ERROR: pg_stat_statements is not installed in this database: run CREATE EXTENSION pg_stat_statements; " +
			"it also requires shared_preload_libraries = 'pg_stat_statements'"},
		{"CREATE EXTENSION pg_stat_statements VERSION '1.8'", workload,
			"ERROR: analyze_workload_indexes needs pg_stat_statements 1.9 or later (installed: 1.8): run ALTER EXTENSION pg_stat_statements UPDATE"},
		{"ALTER EXTENSION pg_stat_statements UPDATE", workload,
			"No query in pg_stat_statements for this database has calls >= 50 and mean time >= 5 ms."},
	} {
		testpg.Exec(t, admin, step.repair)
		args := `{}`
		if step.tool == queries {
			args = `{"queries":["SELECT * FROM p WHERE k = 7","SELECT * FROM \"S\".\"Tiny\" WHERE \"K\" = 7"]}`
		}
		got, isErr := testmcp.New(t, Register, testpg.DSN(testpg.RO(t), name)).Call(t, step.tool, args)
		if isErr {
			got, _, _ = strings.Cut(got, "\n") // PostgreSQL may add a hint, which depends on its version
		}
		test.Like(t, got, step.want, step.repair, " ")
	}
}

// The workload is that of the current database, and the texts of other roles are hidden from a role without
// pg_read_all_stats. A workload whose every text is hidden is not an empty one.
func TestWorkload(t *testing.T) {
	noStats := testpg.Role(t, testpg.RO(t), "indexadv_nostats")
	admin := testpg.Conn(t, testpg.Admin(t))
	testpg.Exec(t, admin, "GRANT SELECT ON ALL TABLES IN SCHEMA public TO indexadv_nostats", "SELECT pg_stat_statements_reset()")
	test.Swap(t, &minMeanMs, 0)
	repeat := func(c *pgx.Conn, sql string) {
		t.Helper()
		testpg.Exec(t, c, slices.Repeat([]string{sql}, 60)...)
	}
	call := func(dsn string) string {
		t.Helper()
		return testmcp.New(t, Register, dsn).OK(t, "analyze_workload_indexes", `{}`)
	}
	repeat(admin, "SELECT * FROM no_usage.hidden WHERE id = 1")
	const hidden = "1 query text hidden: grant pg_read_all_stats to indexadv_nostats to analyze them\n"
	test.Equal(t, call(noStats), "No index recommendation: no query could be analyzed.\n"+hidden)

	own := testpg.Conn(t, noStats)
	repeat(own, "/* secret */ "+eventsQuery)
	repeat(own, "SELECT count(*) FROM accounts WHERE created_at <> now() - interval '1 year'")
	repeat(testpg.Conn(t, testpg.Fresh(t)), "SELECT 1")
	for dsn, last := range map[string]string{noStats: hidden, testpg.RO(t): "Skipped: Q3 (permission denied for schema no_usage)\n"} {
		_, rest, _ := strings.Cut(call(dsn), "\n") // the first line has costs weighted by the duration of the calls
		test.Like(t, rest, `#,cost_change,size,ddl
1,-9<n>%,<size>,"CREATE INDEX ON public.events (account_id, created_at);"
Per query: Q1 -9<n>%, Q2 0.0% (unchanged)
Q1 (calls 60, mean <ms>): SELECT * FROM events WHERE account_id = $1 ORDER BY created_at DESC LIMIT $2
Q2 (calls 60, mean <ms>): SELECT count(*) FROM accounts WHERE created_at <> now() - $1::interval
`+last)
	}
}
