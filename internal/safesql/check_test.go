package safesql

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

// policy builds a Policy from patterns separated by spaces.
func policy(t testing.TB, allow, deny string) *Policy {
	t.Helper()
	p, err := NewPolicy(strings.Fields(allow), strings.Fields(deny))
	test.NoErr(t, err)
	return p
}

// outcome tells what Check did: the rule that refused the statement, the text of an error that is not a Refusal, "gate:"
// and the name of a denied function written as a field, which only the catalog tells from a column, or "" when it is
// accepted.
func outcome(st Statement, err error) string {
	if r, ok := errors.AsType[Refusal](err); ok {
		return r.Rule()
	}
	if err != nil {
		return err.Error()
	}
	for _, r := range st.Unresolved {
		if r.Denied {
			return "gate:" + r.Name
		}
	}
	return ""
}

func TestCheckRefuses(t *testing.T) {
	const (
		statement = "$ statements are not allowed (allowed: SELECT, VALUES, TABLE, WITH, EXPLAIN, SHOW)"
		function  = "function $() is not allowed"
		texts     = "$ is not allowed, since query texts carry the values of other sessions; get_top_queries shows them with literals and comments erased"
		sessions  = "$ is not allowed, since query texts carry the values of other sessions; analyze_locks shows the lock waits and open transactions " +
			"with literals and comments erased from their queries, analyze_db_health counts the sessions"
	)
	p := policy(t, "", "")
	for _, tt := range []struct {
		rule, text string // $ in the text is the end of the rule
		sqls       []string
	}{
		// The rules apply in this order: some statements break a later one too.
		{"multiple-statements", "only one statement per call is allowed", []string{"SELECT 1; DROP TABLE t", "DROP TABLE t; SELECT 1 INTO x"}},
		{"statement:EXPLAIN DELETE", "EXPLAIN is only allowed on SELECT, VALUES, TABLE or WITH … SELECT", []string{
			"EXPLAIN ANALYZE DELETE FROM t", "EXPLAIN DELETE FROM t WHERE pg_notify('a', 'b') IS NULL"}},
		{"select-into", "SELECT … INTO is not allowed", []string{"SELECT * INTO x FROM t FOR UPDATE", "SELECT pg_notify('a', 'b') INTO x",
			"WITH c AS (SELECT * INTO x FROM t) SELECT 1", "EXPLAIN SELECT * INTO t2 FROM t", "SELECT 1 INTO x UNION SELECT 2"}},
		{"row-locking", "row locking (FOR UPDATE/SHARE) is not allowed", []string{"SELECT * FROM t FOR SHARE", "SELECT 1 UNION ALL (SELECT 1 EXCEPT (SELECT x FROM t FOR UPDATE))",
			"WITH d AS (DELETE FROM t RETURNING *) SELECT * FROM d FOR UPDATE"}},
		{"data-modifying-with", "data-modifying WITH (INSERT/UPDATE/DELETE/MERGE) is not allowed", []string{
			"WITH d AS (DELETE FROM t RETURNING *) SELECT pg_notify('a', 'b') FROM d", "EXPLAIN WITH d AS (DELETE FROM t) SELECT 1",
			"SELECT * FROM (WITH d AS (UPDATE t SET x = 1 RETURNING *) SELECT * FROM d) s"}},
		{"function:pg_cancel_backend", function, []string{"SELECT pg_cancel_backend(pid) FROM pg_stat_activity"}},

		{"statement:INSERT", statement, []string{"INSERT INTO t VALUES (1)"}}, {"statement:DROP", statement, []string{"DROP TABLE t"}},
		{"statement:DELETE", statement, []string{"DELETE FROM t", "WITH c AS (SELECT 1) DELETE FROM t"}},
		{"statement:ALTER TABLE", statement, []string{"ALTER TABLE t ADD COLUMN y int"}},
		{"statement:CREATE TABLE", statement, []string{"CREATE TABLE t (x int)"}},
		{"statement:CREATE TABLE AS", statement, []string{"CREATE MATERIALIZED VIEW v AS SELECT 1"}},
		{"statement:VACUUM or ANALYZE", statement, []string{"VACUUM t"}}, {"statement:transaction control", statement, []string{"COMMIT"}},
		{"statement:SET or RESET", statement, []string{"SET TRANSACTION READ WRITE", "SET ROLE postgres", "RESET ALL"}},

		// Every clause that can hold a call: a generic walk must not forget any.
		{"function:lo_get", function, []string{
			"SELECT lo_get(1)", "SELECT * FROM lo_get(1)", "SELECT * FROM lo_get(1) WITH ORDINALITY", "SELECT * FROM ROWS FROM (lo_get(1))",
			"SELECT * FROM accounts a, LATERAL lo_get(a.id)", "SELECT 1 FROM t WHERE lo_get(1) IS NULL", "SELECT 1 FROM t JOIN u ON lo_get(u.id) IS NULL",
			"SELECT 1 FROM t GROUP BY lo_get(1)", "SELECT 1 FROM t GROUP BY a HAVING lo_get(1) IS NULL", "SELECT 1 FROM t ORDER BY lo_get(1)",
			"SELECT sum(a) OVER (PARTITION BY lo_get(1)) FROM t", "SELECT sum(a) OVER w FROM t WINDOW w AS (ORDER BY lo_get(1))",
			"SELECT * FROM (VALUES (lo_get(1))) v(x)", "VALUES (lo_get(1))", "SELECT (SELECT length(lo_get(x)) FROM (VALUES (1)) v(x))",
			"SELECT 1 WHERE EXISTS (SELECT lo_get(1))", "SELECT 1 WHERE 1 IN (SELECT lo_get(1))", "WITH c AS (SELECT lo_get(1)) SELECT * FROM c",
			"SELECT upper(lower(lo_get(1)))", "SELECT lo_get(1)::text", "SELECT CASE WHEN true THEN lo_get(1) END", "SELECT coalesce(NULL, lo_get(1))",
			"SELECT count(*) FILTER (WHERE lo_get(1) IS NULL) FROM t", "SELECT sum(lo_get(1)) FROM t", "SELECT 1 UNION SELECT lo_get(1)",
			"SELECT 1 LIMIT lo_get(1)", "EXPLAIN SELECT lo_get(1)", "EXPLAIN (ANALYZE) SELECT * FROM lo_get(1)"}},
		{"function:pg_notify", function, []string{"SELECT pg_notify('a', 'b'), lo_get(1)"}}, // the first one of the text
		{"function:pg_catalog.set_config", function, []string{"SELECT pg_catalog.SET_CONFIG('statement_timeout', '0', false)"}},
		{"function:LO_IMPORT", function, []string{`SELECT "LO_IMPORT"('x')`}},
		{"function:lo_/x", function, []string{`SELECT "lo_/x"(1)`}},

		{"activity:pg_stat_activity", sessions, []string{"SELECT pid, query FROM pg_stat_activity", "SELECT state, count(*) FROM pg_stat_activity GROUP BY 1",
			"SELECT 1 WHERE EXISTS (SELECT 1 FROM pg_catalog.pg_stat_activity)", "TABLE pg_stat_activity",
			"EXPLAIN WITH a AS (SELECT * FROM pg_stat_activity) SELECT * FROM a"}},
		{"activity:pg_stat_get_activity", sessions, []string{"SELECT (pg_stat_get_activity(NULL)).query", "SELECT (NULL::int).pg_stat_get_activity"}},
		{"activity:pg_stat_get_backend_activity", sessions, []string{"SELECT pg_catalog.pg_stat_get_backend_activity(1)",
			"SELECT x.pg_stat_get_backend_activity FROM abs(1) AS x"}},
		{"activity:pg_stat_statements", texts, []string{"SELECT query FROM public.pg_stat_statements", "SELECT * FROM pg_stat_statements(true)"}},
		{"activity:pg_stat_monitor", texts, []string{"SELECT query FROM pg_stat_monitor"}},
		{"activity:pg_qualstats_pretty", texts, []string{"SELECT * FROM pg_qualstats_pretty"}},
		{"activity:citus_stat_activity", sessions, []string{"SELECT query FROM citus_stat_activity"}},
		{"activity:citus_dist_stat_activity", sessions, []string{"SELECT query FROM pg_catalog.citus_dist_stat_activity"}},
		{"activity:citus_lock_waits", sessions, []string{"SELECT blocked_statement FROM citus_lock_waits"}},
		{"activity:citus_stat_statements", texts, []string{"SELECT query FROM citus_stat_statements"}},
	} {
		_, name, _ := strings.Cut(tt.rule, ":")
		for _, sql := range tt.sqls {
			st, err := Check(sql, p)
			test.Equal(t, outcome(st, err), tt.rule, sql)
			test.Equal(t, fmt.Sprint(err), "restricted mode: "+strings.ReplaceAll(tt.text, "$", name), sql)
		}
	}
}

// Neither a syntax error nor an empty query is a Refusal, which the call log counts.
func TestCheckErrors(t *testing.T) {
	p := policy(t, "", "")
	for sql, want := range map[string]string{
		"": errEmpty, "  -- x\n /* y */ ": errEmpty,
		"SELEC 1":        `syntax error: syntax error at or near "SELEC" (position 1)`,
		"SELECT 1 +":     "syntax error: syntax error at end of input (position 11)",
		`SELECT E'\xff'`: `syntax error: invalid byte sequence for encoding "UTF8": 0xff`, // without a position from the parser
	} {
		test.Equal(t, outcome(Check(sql, p)), want, sql)
		if _, _, err := Classify(sql); want != errEmpty {
			test.Err(t, err, want)
		}
	}
	_, err := Check("SELECT 1", nil)
	test.Err(t, err, "nil policy")
}

// funcRefs reads calls such as "now s.f .id !.ts_stat": "." starts a name written as a field, "!" one the name rules deny.
func funcRefs(calls string) (out []FuncRef) {
	for _, c := range strings.Fields(calls) {
		c, denied := strings.CutPrefix(c, "!")
		c, field := strings.CutPrefix(c, ".")
		parts := append([]string{""}, strings.Split(c, ".")...)
		out = append(out, FuncRef{Schema: parts[len(parts)-2], Name: parts[len(parts)-1], Full: c, Implicit: field, Denied: denied})
	}
	return out
}

// Check leaves to the gate the calls that no name rule settles, once each, in source order and with the case that pg_proc
// holds, then the names written as fields.
func TestCheckAccepts(t *testing.T) {
	p := policy(t, "score pg_sleep", "")
	for sql, calls := range map[string]string{
		"SELECT 1;": "", "VALUES (1), (2)": "", "TABLE accounts": "", "SELECT 1 UNION SELECT 2": "", "WITH c AS (SELECT 1) SELECT * FROM c": "",
		"SELECT dealloc FROM pg_stat_statements_info":                                     "", // it holds no query text
		"SELECT now(), count(*), ST_Distance(a, b), my_schema.score(x) FROM t GROUP BY 1": "now count st_distance",
		// The tree holds OFFSET before LIMIT: the order comes from the locations.
		"SELECT lower(b), lower(a), b.f(), a.f(), db.a.g() FROM t WHERE c() ORDER BY a.f() LIMIT d() OFFSET e()": "lower b.f a.f db.a.g c d e",
		`SELECT "MyFunc"(), utl_file.fopen('/tmp', 'x', 'w')`:                                                    "MyFunc utl_file.fopen",
		"SELECT (42::bigint).pg_try_advisory_lock.text":                                                          "!.pg_try_advisory_lock .text",
		"SELECT x.ts_stat, x.pg_sleep FROM upper('a') AS x":                                                      "upper !.ts_stat",
		"SELECT t.id, t.*, s.t.id, (t).*, (x).b.a, t.b FROM t":                                                   ".id .a .b",
		// PostgreSQL 14 to 16 read this syntax as the call of a function of that name, which a user may have created.
		`SELECT json_value(x, '$'), json_query(x, '$'), json_exists(x, '$'), json(x), json_scalar(1), json_serialize(x), json_array(1, 2),
			json_object('a': 1), json_arrayagg(x), json_objectagg(k: x), x IS JSON FROM t`: "json_value json_query json_exists json json_scalar " +
			"json_serialize json_array json_object json_arrayagg json_objectagg",
		"SELECT json_array(SELECT 1)": "json_array", "SELECT merge_action()": "merge_action",
	} {
		st, err := Check(sql, p)
		test.NoErr(t, err)
		test.Equal(t, st, Statement{Kind: Select, Unresolved: funcRefs(calls)}, sql)
		test.Equal(t, st.Executes(), true, sql)
	}
	// Two functions whose names read the same once joined.
	st, err := Check(`SELECT "a.b".c(), a."b.c"()`, p)
	test.NoErr(t, err)
	test.Equal(t, st.Unresolved, []FuncRef{{Schema: "a.b", Name: "c", Full: "a.b.c"}, {Schema: "a", Name: "b.c", Full: "a.b.c"}})
	for options, analyze := range map[string]bool{
		"": false, "(ANALYZE false)": false, "(ANALYZE off)": false, "(ANALYZE 0)": false, "ANALYZE": true, "(ANALYZE, BUFFERS)": true,
		"(ANALYSE)": true, "(ANALYZE true, VERBOSE off)": true, "(ANALYZE on)": true, "(ANALYZE '')": true,
	} {
		st, err := Check("EXPLAIN "+options+" SELECT 1", p)
		test.NoErr(t, err)
		test.Equal(t, st, Statement{Kind: Explain, Analyze: analyze}, options)
		test.Equal(t, st.Executes(), analyze, options) // a plain EXPLAIN evaluates no volatile function
	}
	st, err = Check("SHOW server_version", p)
	test.NoErr(t, err)
	test.Equal(t, st, Statement{Kind: Show})
	test.Equal(t, st.Executes(), false)
}

func TestHasFuncCall(t *testing.T) {
	for sql, want := range map[string]bool{
		"": false, "SELECT * FROM t": false, "SELECT a + b FROM t WHERE a > 1 ORDER BY b LIMIT 10": false, "SELECT a::text FROM t": false,
		"SELECT f(x) FROM t": true, "SELECT count(*) FROM t": true, "SELECT * FROM generate_series(1, 5)": true, "SELECT (SELECT now())": true,
		"SELECT f(": true, // unreadable: the cautious side
	} {
		test.Equal(t, HasFuncCall(sql), want, sql)
	}
}

// Classify applies no rule: a denied call or a lock leaves a SELECT that a cursor can run.
func TestClassify(t *testing.T) {
	for kind, sqls := range map[Kind][]string{
		Select:  {"VALUES (1)", "SELECT pg_terminate_backend(1)", "SELECT * FROM t FOR UPDATE"},
		Explain: {"EXPLAIN ANALYZE DELETE FROM t"},
		Show:    {"SHOW ALL"},
		Other: {"COMMIT", "UPDATE t SET x = 1", "SELECT * INTO t2 FROM t", "WITH d AS (DELETE FROM t RETURNING *) SELECT * FROM d",
			"SELECT * FROM (WITH d AS (DELETE FROM t RETURNING *) SELECT * FROM d) s"},
	} {
		for _, sql := range sqls {
			test.Equal(t, fmt.Sprint(Classify(sql)), fmt.Sprint(1, kind, nil), sql)
		}
	}
	for sql, count := range map[string]int{"": 0, "-- nothing": 0, "SELECT 1; SELECT 2": 2} {
		test.Equal(t, fmt.Sprint(Classify(sql)), fmt.Sprint(count, 0, nil), sql)
	}
}
