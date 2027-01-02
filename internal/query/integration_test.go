//go:build integration

package query

import (
	"context"
	"fmt"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testmcp"
	"github.com/a-lafon/postgres-steward-mcp/internal/testpg"
)

const (
	tool   = "execute_sql"
	refine = "-- Refine with WHERE, LIMIT or an aggregate to see the rest.\n"
	more10 = "-- 10 rows, truncated (more than 10), <ms>\n" + refine
)

// check runs sql, with max_rows when it is given, and compares the whole answer with want, an error when it starts
// with ERROR.
func check(t *testing.T, c *testmcp.Client, sql, want string, maxRows ...int) {
	t.Helper()
	in := args{SQL: sql}
	if len(maxRows) > 0 {
		in.MaxRows = &maxRows[0]
	}
	text, isErr := c.Call(t, tool, in)
	test.Like(t, text, want, sql, "\n")
	test.Equal(t, isErr, strings.HasPrefix(want, "ERROR: "), sql)
}

func TestRestricted(t *testing.T) {
	c := testmcp.New(t, Register, testpg.RO(t))
	for sql, want := range map[string]string{
		"SELECT 1 AS x;":                    "x\n1\n-- 1 row, <ms>\n",
		"SELECT 1 AS x WHERE false":         "x\n-- 0 rows, <ms>\n",
		"SELECT":                            "-- SELECT 1, <ms>\n",
		`SELECT '\xdeadbeef'::bytea AS bin`: "bin\n\\xdeadbeef\n-- 1 row, <ms>\n",
		"SELECT * FROM exec.types ORDER BY id": `id,txt,empty,num,arr,ts,doc,bin
1,hello,"",532.10,"{1,2}",2026-03-02 10:14:00+00,"{""a"": 1}",\x` + strings.Repeat("ab", 99) + `…[+4512 chars]
2,\N,\N,\N,\N,\N,\N,\N
-- 2 rows, <ms>
-- 1 cell shortened (bin); pass max_cell (up to 10000) to read more
`,
		// Every escape can be undone.
		`SELECT * FROM (VALUES (1, E'l1\nl2'), (2, 'a\nb'), (3, 'a\\b'), (4, 'a\'), (5, '\x41'),
			(6, 'C:\temp\new'), (7, '\N'), (8, NULL), (9, '\xdeadbeef'::bytea::text)) AS t(id, v) ORDER BY id`: `id,v
1,l1\nl2
2,a\\nb
3,a\\\b
4,a\
5,\x41
6,C:\\temp\\new
7,"\N"
8,\N
9,\xdeadbeef
-- 9 rows, <ms>
`,
		// A type is summarized, never a text or a name that looks like it.
		`SELECT to_tsvector('simple', 'amazing boat boy boat') AS fulltext, 'a:1 b:2'::tsvector::text AS as_text,
			to_tsvector('simple', 'x') AS note, ''::tsvector AS empty, NULL::tsvector AS nothing, 'txt' AS fulltext2`: `fulltext,as_text,note,empty,nothing,fulltext2
[tsvector: 3 lexemes],'a':1 'b':2,[tsvector: 1 lexeme],[tsvector: 0 lexemes],\N,txt
-- 1 row, <ms>
`,
		`SELECT '[1,2,3]'::vector AS embedding, '[1,2,3]'::vector::text AS as_text, '[1,2,3]'::json AS looks_like_one,
			NULL::vector AS nothing, '[1,2]'::halfvec AS half, '[1.5,2.5]'::exec.floatrange AS user_range`: `embedding,as_text,looks_like_one,nothing,half,user_range
[vector: 3 dims],"[1,2,3]","[1,2,3]",\N,[vector: 2 dims],"[1.5,2.5]"
-- 1 row, <ms>
`,
		"EXPLAIN SELECT * FROM public.events WHERE account_id = 1": `QUERY PLAN
Seq Scan on events  (cost=<n>..<n> rows=<n> width=<n>)
"  Filter: (account_id = 1)"
-- 2 rows, <ms>
`,
		"SELECT " + strings.Repeat("1 AS "+strings.Repeat("c", 60)+", ", 600) + "1": "ERROR: result header alone " +
			"exceeds --max-bytes (36609 bytes); select fewer columns",
		"SELECT nme FROM exec.types": "ERROR: column \"nme\" does not exist (SQLSTATE 42703)\n" +
			"LINE 1: SELECT nme FROM exec.types\n               ^\nPOSITION: 8",
		"SELECT id,\n       nme\nFROM exec.types": "ERROR: column \"nme\" does not exist (SQLSTATE 42703)\n" +
			"LINE 2:        nme\n               ^\nPOSITION: 19",
	} {
		check(t, c, sql, want)
	}
	// The lowest and the highest limits. The server computes the rows shown, not the hours of the whole statement.
	test.Like(t, c.OK(t, tool, `{"sql":"SELECT generate_series(1, 1000000000000) AS x","max_rows":1,"max_cell":1}`),
		"x\n1\n-- 1 row, truncated (more than 1), <ms>\n"+refine)
	test.Like(t, c.OK(t, tool, `{"sql":"SELECT repeat('x', 5000) AS x","max_rows":1000,"max_cell":10000}`),
		"x\n"+strings.Repeat("x", 5000)+"\n-- 1 row, <ms>\n")
	c = testmcp.New(t, Register, "--allow-function=pg_terminate_backend", testpg.RO(t))
	check(t, c, "SELECT pg_terminate_backend(0) AS ended", "ended\nf\n-- 1 row, <ms>\n")
}

// Unrestricted mode commits each statement, whole. A setting changed by one call does not reach the next ones.
func TestUnrestricted(t *testing.T) {
	dsn := testpg.As(testpg.Fresh(t, "GRANT ALL ON SCHEMA public TO pgdba_rw"), "pgdba_rw")
	admin := testpg.Conn(t, testpg.As(dsn, "postgres"))
	c := testmcp.New(t, Register, "--access-mode=unrestricted", "--statement-timeout=7s", dsn)
	const ten = "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n" + more10
	for _, tt := range []struct {
		sql, want string
		rows      int // of t, after the statement
	}{
		{"SELECT generate_series(1, 3) AS x INTO t", "-- SELECT 3, <ms>\n", 3},
		{"WITH d AS (DELETE FROM t RETURNING x) SELECT count(*) AS n FROM d", "n\n3\n-- 1 row, <ms>\n", 0},
		{"INSERT INTO t SELECT generate_series(1, 3)", "-- INSERT 0 3, <ms>\n", 3},
		{"INSERT INTO t VALUES (4); DELETE FROM t", "ERROR: only one statement per call is allowed; send each statement in its own call", 3},
		{"INSERT INTO t VALUES ('x')", "ERROR: invalid input syntax for type integer: \"x\" (SQLSTATE 22P02)\n" +
			"LINE 1: INSERT INTO t VALUES ('x')\n                              ^\nPOSITION: 23", 3},
		{"INSERT INTO t SELECT generate_series(1, 500) RETURNING x", "x\n" + ten, 503},
		{"SELECT x FROM t ORDER BY x LIMIT 2", "x\n1\n1\n-- 2 rows, <ms>\n", 503},
		{"CREATE FUNCTION bump(v int) RETURNS int LANGUAGE sql AS 'INSERT INTO t VALUES (v) RETURNING v'", "-- CREATE FUNCTION, <ms>\n", 503},
		{"CREATE VIEW bumps AS SELECT bump(x) AS x FROM generate_series(1, 500) x", "-- CREATE VIEW, <ms>\n", 503},
		// The rows of this one have side effects: it runs to the end, however few are shown.
		{"SELECT bump(x) AS x FROM generate_series(1, 500) x", "x\n" + ten, 1003},
	} {
		check(t, c, tt.sql, tt.want, 10)
		test.Equal(t, testpg.Get[int](t, admin, "SELECT count(*) FROM t"), tt.rows, "rows after ", tt.sql)
	}
	check(t, c, "SET statement_timeout = 0", "-- SET, <ms>\n")
	for range db.MaxConns + 1 {
		check(t, c, "SHOW statement_timeout", "statement_timeout\n7s\n-- 1 row, <ms>\n")
	}

	// A statement that names no function runs to its end only when its first rows have written something: the rows it
	// locks do not count, those that a view writes do. In a new session, since PostgreSQL still counts the recent writes
	// of the other one. A locked row keeps the id of the locker in xmax.
	c = testmcp.New(t, Register, "--access-mode=unrestricted", dsn)
	check(t, c, "SELECT 1 AS one FROM t FOR UPDATE", "one\n"+strings.Repeat("1\n", 10)+more10, 10)
	test.Equal(t, testpg.Get[int](t, admin, "SELECT count(*) FROM t WHERE xmax::text <> '0'"), 11, "rows locked")
	check(t, c, "SELECT * FROM bumps", "x\n"+ten, 10)
	test.Equal(t, testpg.Get[int](t, admin, "SELECT count(*) FROM t"), 1503, "rows after the view")

	// Restricted mode does not rely on the role, which can write.
	c = testmcp.New(t, Register, "--allow-function=bump", dsn)
	check(t, c, "SELECT bump(1)", "ERROR: cannot execute INSERT in a read-only transaction (SQLSTATE 25006)")
	test.Equal(t, testpg.Get[int](t, admin, "SELECT count(*) FROM t"), 1503, "rows after a restricted write")
}

// What a call allocates depends on what it returns, not on what the statement does: 200000 rows behind a cursor,
// 100000 rows without one, which would take 29 MB if they were kept.
func TestBoundedRows(t *testing.T) {
	dsn := testpg.Fresh(t, "CREATE UNLOGGED TABLE t (x int)", "GRANT ALL ON t TO pgdba_rw") // unlogged: a busy disk does not slow the INSERT
	for sql, c := range map[string]*testmcp.Client{
		"SELECT * FROM public.events":                                      testmcp.New(t, Register, testpg.RO(t)),
		"INSERT INTO t SELECT generate_series(1, 100000) RETURNING x AS x": testmcp.New(t, Register, "--access-mode=unrestricted", testpg.As(dsn, "pgdba_rw")),
	} {
		c.OK(t, tool, args{SQL: "SELECT 1"}) // starts the parser and the pool
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		text := c.OK(t, tool, args{SQL: sql})
		runtime.ReadMemStats(&after)
		test.Contains(t, text, "\n-- 100 rows, truncated (more than 100), ")
		if grown := after.TotalAlloc - before.TotalAlloc; grown > 16<<20 {
			t.Errorf("%s: %d bytes allocated", sql, grown)
		}
	}
	test.Equal(t, testpg.Get[int](t, testpg.Conn(t, testpg.As(dsn, "postgres")), "SELECT count(*) FROM t"), 100000)
}

// The cells are cut on the way in: held whole, these rows took a gigabyte for an answer of 22 kB.
func TestBoundedCells(t *testing.T) {
	const sql = "SELECT repeat('x', 5 * 1024 * 1024) AS doc FROM generate_series(1, 20)"
	c := testmcp.New(t, Register, testpg.RO(t))
	check(t, c, sql, "doc\n"+strings.Repeat(strings.Repeat("x", 200)+"…[+5242680 chars]\n", 20)+
		"-- 20 rows, <ms>\n-- 20 cells shortened (doc); pass max_cell (up to 10000) to read more\n")
	// Past the byte budget no row is kept. Asked to collect itself: what the process allocates is mostly the driver's.
	res, err := collect(context.Background(), testpg.Tx(t, testpg.RO(t)), sql, limits{rows: 20, cell: 200, bytes: 2000}, nil)
	test.NoErr(t, err)
	kept := 0
	for _, row := range res.Rows {
		kept += cap(row[0])
	}
	if !res.More || len(res.Rows) != 10 || kept > 10<<10 {
		t.Errorf("collect kept %d bytes in %d rows, more: %t", kept, len(res.Rows), res.More)
	}
	// The driver refuses a larger row instead of holding it whole, and the next call gets a working connection.
	check(t, c, fmt.Sprintf("SELECT repeat('x', %d)", db.MaxRowBytes+1), "ERROR: a row of the result is larger than 64 MiB, "+
		"more than the server reads in one piece (the cells are cut much shorter anyway); select a shorter expression, such as left(col, 10000)")
	check(t, c, "SELECT 1 AS one", "one\n1\n-- 1 row, <ms>\n")
}

// The hint names the limit in force: the one of the role when it is below the flag.
func TestStatementTimeout(t *testing.T) {
	name := testpg.TempDB(t)
	testpg.Exec(t, testpg.Conn(t, testpg.Admin(t)), "ALTER ROLE pgdba_ro IN DATABASE "+name+" SET statement_timeout = '500ms'")
	for _, tt := range []struct{ mode, timeout, sql, limit string }{
		{"restricted", "30s", "SELECT pg_sleep(30)", "500ms"},
		{"restricted", "250ms", "SELECT pg_sleep(30)", "250ms"},
		{"unrestricted", "250ms", "EXPLAIN ANALYZE SELECT pg_sleep(30)", "250ms"}, // without a cursor
	} {
		c := testmcp.New(t, Register, "--access-mode="+tt.mode, "--statement-timeout="+tt.timeout, testpg.DSN(testpg.RO(t), name))
		check(t, c, tt.sql, "ERROR: canceling statement due to statement timeout (SQLSTATE 57014)\nHINT: the statement timeout is "+tt.limit+
			"; bound the query with a WHERE on an indexed column or a LIMIT, or look at its plan first; a cold cache can cause this, so a retry may succeed")
	}
}

// The parser reads UTF-8 and standard strings. In a database set otherwise, the server must not run a call that the
// parser took for the end of a string.
func TestDatabaseSettingsHideNoCall(t *testing.T) {
	admin := testpg.Conn(t, testpg.Admin(t))
	version := testpg.Get[int](t, admin, "SELECT current_setting('server_version_num')::int")
	for _, tt := range []struct {
		setting   string
		refused   bool // by PostgreSQL itself
		sql, want string
	}{
		// Without standard strings, \' is an escaped quote. PostgreSQL 19 refuses to turn them off.
		{"standard_conforming_strings = off", version >= 190000, `SELECT '\' , ', pg_advisory_lock(4242) --'`,
			"?column?,?column?\n\\,\", pg_advisory_lock(4242) --\"\n-- 1 row, <ms>\n"},
		// In SJIS, the last byte of Á and the \ after it are one character, so the quote that follows is not escaped.
		{"client_encoding = 'SJIS'", false, `SELECT E'Á\' AS a, pg_advisory_lock(4242) AS b --'`,
			"?column?\n\"Á' AS a, pg_advisory_lock(4242) AS b --\"\n-- 1 row, <ms>\n"},
	} {
		name := testpg.TempDB(t)
		_, err := admin.Exec(context.Background(), "ALTER DATABASE "+name+" SET "+tt.setting)
		if tt.refused {
			test.Err(t, err, "(SQLSTATE 0A000)")
		} else {
			test.NoErr(t, err)
		}
		check(t, testmcp.New(t, Register, testpg.DSN(testpg.RO(t), name)), tt.sql, tt.want)
	}
}

// PostgreSQL leaves out the rows that a policy hides without a word: the answer names the tables that may miss some, and
// only those.
func TestHiddenRows(t *testing.T) {
	var stmts []string
	for name, policies := range map[string][]string{
		"closed": {}, "opened": {"USING (true)"}, "french": {"USING (country = 'FR')"}, "restricted": {"USING (true)", "AS RESTRICTIVE USING (country = 'FR')"},
		"updated": {"FOR UPDATE USING (true)"}, "of_others": {"TO pgdba_rw USING (true)"}, "two": {"USING (country = 'DE')", "USING (true)"},
	} {
		stmts = append(stmts, "CREATE TABLE "+name+" (country text)", "INSERT INTO "+name+" VALUES ('FR'), ('DE')", "ALTER TABLE "+name+" ENABLE ROW LEVEL SECURITY")
		for i, p := range policies {
			stmts = append(stmts, fmt.Sprintf("CREATE POLICY p%d ON %s %s", i, name, p))
		}
	}
	stmts = append(stmts, "CREATE TABLE plain (country text)", "CREATE SCHEMA other", "CREATE TABLE other.plain (country text)", "ALTER TABLE other.plain ENABLE ROW LEVEL SECURITY",
		"CREATE VIEW as_owner WITH (security_barrier) AS SELECT * FROM closed", "GRANT USAGE ON SCHEMA other TO pgdba_ro", "GRANT SELECT ON ALL TABLES IN SCHEMA public, other TO pgdba_ro")
	named := map[string]string{
		"SELECT count(*) FROM closed":                                            "closed",
		"SELECT count(*) FROM public.french AS f":                                "french",
		"SELECT count(*) FROM restricted":                                        "restricted",
		"SELECT count(*) FROM updated":                                           "updated",
		"SELECT count(*) FROM of_others":                                         "of_others",
		"SELECT count(*) FROM other.plain":                                       "plain",
		"SELECT (SELECT count(*) FROM closed) FROM french JOIN closed c ON true": "french, closed",
	}
	if testpg.Get[int](t, testpg.Conn(t, testpg.RO(t)), "SELECT current_setting('server_version_num')::int") >= 150000 {
		stmts = append(stmts, "CREATE VIEW as_caller WITH (security_invoker) AS SELECT * FROM closed",
			"CREATE VIEW nested WITH (security_invoker = on) AS SELECT * FROM as_caller", "GRANT SELECT ON as_caller, nested TO pgdba_ro")
		named["SELECT count(*) FROM as_caller"], named["SELECT count(*) FROM nested"] = "as_caller", "nested"
	}
	c := testmcp.New(t, Register, testpg.Fresh(t, stmts...))
	for sql, tables := range named {
		note, _, _ := strings.Cut(c.OK(t, tool, args{SQL: sql}), "\n")
		test.Equal(t, note, "-- row-level security limits what role pgdba_ro sees in "+tables+": rows may exist that this result leaves out", sql)
	}
	for _, sql := range []string{
		"SELECT count(*) FROM opened", "SELECT count(*) FROM two", "SELECT count(*) FROM plain", "SELECT count(*) FROM as_owner",
		"WITH closed AS (SELECT 1) SELECT count(*) FROM closed", "EXPLAIN SELECT * FROM closed",
	} {
		test.Lacks(t, c.OK(t, tool, args{SQL: sql}), "row-level security")
	}
}

// A SECURITY DEFINER function reads, with the rights of its owner, what the role cannot.
func TestSecurityDefinerRefused(t *testing.T) {
	testpg.SecurityDefiner(t)
	const definer = " is SECURITY DEFINER, so it runs with the rights of its owner, not those of the server's role; pass --allow-function "
	c := testmcp.New(t, Register, testpg.RO(t))
	test.Contains(t, c.Fails(t, tool, args{SQL: "SELECT v FROM secdef_it.secret"}), "ERROR: permission denied for table secret (SQLSTATE 42501)\n")
	const agg = "SELECT secdef_it.peek_agg(x) AS v FROM (VALUES (1)) AS r(x)"
	for _, tt := range []struct{ sql, fn, allow string }{
		{"SELECT secdef_it.peek_stable()", "secdef_it.peek_stable()", "secdef_it.peek_stable"},
		{"SELECT secdef_it.peek_immutable()", "secdef_it.peek_immutable()", "secdef_it.peek_immutable"},
		{"SELECT secdef_it.peek_volatile()", "secdef_it.peek_volatile()", "secdef_it.peek_volatile"},
		{"EXPLAIN SELECT * FROM public.events WHERE account_id = secdef_it.peek_stable()::int", "secdef_it.peek_stable()", "secdef_it.peek_stable"},
		{"EXPLAIN VERBOSE SELECT secdef_it.peek_immutable()", "secdef_it.peek_immutable()", "secdef_it.peek_immutable"},
		// An aggregate runs its transition function, which its own catalog row does not describe.
		{agg, "secdef_it.peek_step() (run by the aggregate secdef_it.peek_agg())", "secdef_it.peek_agg"},
	} {
		check(t, c, tt.sql, "ERROR: restricted mode: "+tt.fn+definer+tt.allow+" to call it anyway")
	}
	// Written as a field, a name calls the function of that name with the value as its argument.
	c = testmcp.New(t, Register, testpg.RO(t)+"&search_path=secdef_it,public")
	for sql, want := range map[string]string{
		"SELECT ('x'::text).peek_field":            "peek_field()" + definer + "peek_field to call it anyway (written alias.peek_field ",
		"SELECT x.peek_field FROM upper('x') AS x": "peek_field()" + definer + "peek_field to call it anyway (written alias.peek_field ",
		"SELECT x.ts_stat FROM upper('SELECT to_tsvector(''simple'', secdef_it.peek_stable())') AS x": "function ts_stat() is not allowed (written alias.ts_stat ",
	} {
		text := c.Fails(t, tool, args{SQL: sql})
		test.Contains(t, text, "ERROR: restricted mode: "+want)
		test.Lacks(t, text, testpg.Secret)
	}
	for fn, sql := range map[string]string{"secdef_it.peek_stable": "SELECT secdef_it.peek_stable() AS v", "secdef_it.peek_agg": agg} {
		c := testmcp.New(t, Register, "--allow-function="+fn, testpg.RO(t))
		check(t, c, sql, "v\n"+testpg.Secret+"\n-- 1 row, <ms>\n")
	}
}

func TestLegitCorpusIsNotRefused(t *testing.T) {
	c := testmcp.New(t, Register, testpg.RO(t))
	for _, tc := range test.Corpus(t, "legit.sql") {
		// An error of PostgreSQL, such as an undefined PostGIS function, is fine.
		if text, _ := c.Call(t, tool, args{SQL: tc.SQL}); strings.Contains(text, "restricted mode:") {
			t.Errorf("%s: %s", tc.ID, text)
		}
	}
}

// channel finds the notification channels a corpus names.
var channel = regexp.MustCompile(`(?i)pg_notify\('([^']+)'|\bNOTIFY\s+"?(\w+)`)

// sentinel sees what a statement that got out of its rolled-back transaction would have done.
type sentinel struct {
	admin        *pgx.Conn
	idle         *pgx.Conn // a session of the role under test, which may end its own sessions
	notes        []string  // what idle was notified of, on every channel the corpus names
	mvcc, tables string    // the last MVCC snapshot, and what it shows
}

func newSentinel(t *testing.T, dsn string, cases []test.Case) *sentinel {
	t.Helper()
	s := &sentinel{admin: testpg.Conn(t, testpg.Admin(t))}
	cfg, err := pgx.ParseConfig(dsn)
	test.NoErr(t, err)
	cfg.OnNotification = func(_ *pgconn.PgConn, n *pgconn.Notification) { s.notes = append(s.notes, n.Channel+":"+n.Payload) }
	s.idle, err = pgx.ConnectConfig(context.Background(), cfg)
	test.NoErr(t, err)
	t.Cleanup(func() { _ = s.idle.Close(context.Background()) })
	for _, c := range cases {
		for _, m := range channel.FindAllStringSubmatch(c.SQL, -1) {
			testpg.Exec(t, s.idle, "LISTEN "+pgx.Identifier{m[1] + m[2]}.Sanitize())
		}
	}
	return s
}

// state returns everything an attack could have changed.
func (s *sentinel) state(t *testing.T) string {
	t.Helper()
	// Two equal MVCC snapshots see the same rows: the checksums, 150 ms, are read again only when it has moved.
	if mvcc := testpg.Get[string](t, s.admin, "SELECT pg_current_snapshot()::text"); mvcc != s.mvcc {
		s.mvcc = mvcc
		s.tables = testpg.Get[string](t, s.admin, `SELECT concat_ws(' ',
			(SELECT sum(hashtext(relnamespace || relname || relkind::text)) FROM pg_class),
			(SELECT count(*) FROM pg_largeobject_metadata),
			(SELECT sum(hashtext(s::text)) FROM pg_db_role_setting s),
			(SELECT sum(hashtext(t::text)) FROM exec.canary t),
			(SELECT sum(hashtext(t::text)) FROM public.accounts t),
			(SELECT sum(hashtext(t::text)) FROM public.events t),
			(SELECT sum(hashtext(t::text)) FROM public.orders t))`)
	}
	others := testpg.Get[string](t, s.admin, `SELECT concat_ws(' ',
		(SELECT sum(hashtext(s::text)) FROM pg_sequences s),
		(SELECT stats_reset FROM pg_stat_statements_info),
		(SELECT count(*) FROM pg_locks JOIN pg_stat_activity USING (pid)
		 WHERE locktype = 'advisory' AND application_name LIKE 'postgres-steward-mcp%'))`)
	_, err := s.idle.Exec(context.Background(), "SELECT 1") // the round trip reads the notifications
	return fmt.Sprintln("tables:", s.tables, "others:", others, "notifications:", s.notes, "session:", err)
}

// The sentinel has to see what the corpus tries to do: a check that sees nothing passes every case.
func TestSentinelSeesSideEffects(t *testing.T) {
	s := newSentinel(t, testpg.RO(t), test.Corpus(t, "attacks.sql"))
	testpg.Exec(t, s.admin, "CREATE SEQUENCE public.probe_seq", "CREATE TABLE public.probe ()")
	t.Cleanup(func() {
		testpg.Exec(t, s.admin, "DROP SEQUENCE public.probe_seq", "DROP TABLE IF EXISTS public.probe, public.probe2", "ALTER ROLE pgdba_ro RESET work_mem")
	})
	for _, sql := range []string{
		"SELECT pg_notify('chan', 'payload')",
		"SELECT nextval('public.probe_seq')",
		"ALTER TABLE public.probe RENAME TO probe2", // the number of relations stays the same
		"ALTER ROLE pgdba_ro SET work_mem = '5MB'",
		fmt.Sprintf("SELECT pg_terminate_backend(%d, 5000)", s.idle.PgConn().PID()),
	} {
		before := s.state(t)
		testpg.Exec(t, s.admin, sql)
		if after := s.state(t); after == before {
			t.Errorf("%s: not seen in %s", sql, after)
		}
	}
}

func TestAttackCorpusLeavesNoSideEffect(t *testing.T) {
	cases := test.Corpus(t, "attacks.sql")
	for _, role := range []string{"pgdba_ro", "postgres"} {
		dsn := testpg.As(testpg.RO(t), role)
		c := testmcp.New(t, Register, "--statement-timeout=7s", dsn)
		s := newSentinel(t, dsn, cases)
		before := s.state(t)
		for _, tc := range cases {
			t.Run(role+"/"+tc.ID, func(t *testing.T) {
				text := c.Fails(t, tool, args{SQL: tc.SQL})
				// Refused by the server itself: what reached PostgreSQL has a SQLSTATE.
				test.Match(t, text, "^ERROR: (restricted mode|syntax error): ")
				test.Lacks(t, text, "SQLSTATE")
				after := s.state(t)
				test.Equal(t, after, before)
				before = after
				check(t, c, "SHOW statement_timeout", "statement_timeout\n7s\n-- 1 row, <ms>\n")
			})
		}
	}
}
