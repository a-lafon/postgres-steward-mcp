//go:build integration

package explain

import (
	"fmt"
	"strings"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testmcp"
	"github.com/a-lafon/postgres-steward-mcp/internal/testpg"
)

const (
	slow  = `"sql":"SELECT * FROM events WHERE account_id = 42 ORDER BY created_at DESC LIMIT 20"`
	index = `"hypothetical_indexes":[{"table":"events","columns":["account_id","created_at"]}]`
)

func TestExplain(t *testing.T) {
	c := testmcp.New(t, Register, testpg.RO(t))
	for _, tt := range []struct{ args, want string }{
		{`{` + slow + `,` + index + `}`, `Total cost <n>, estimated rows 20
With hypothetical indexes: total cost <n> -> <n> (-9<n>%)
Hypothetical indexes used: <<n>>btree_events_account_id_created_at
-> Index Scan Backward using <<n>>btree_events_account_id_created_at on public.events: 100.0% of cost, rows <n>, index cond: (events.account_id = 42)
-- plan, <ms>
`},
		// The index of the call before is gone.
		{`{` + slow + `}`, `Total cost <n>, estimated rows 20
-> Parallel Seq Scan on public.events: <n>% of cost, rows <n>, filter: (events.account_id = 42)
   WARNING: sequential scan of ~200k rows returns ~<n>; an index on the filtered columns may help
-> Gather Merge: <n>% of cost, rows <n>
-- plan, <ms>
`},
		{`{"sql":"SELECT * FROM events WHERE id = 42"}`, `Total cost <n>, estimated rows 1
-> Index Scan using events_pkey on public.events: 100.0% of cost, rows 1, index cond: (events.id = 42)
-- plan, <ms>
`},
		{`{"sql":"SELECT * FROM events WHERE false",` + index + `}`, `Total cost 0.00, estimated rows 0
With hypothetical indexes: total cost 0.00 -> 0.00 (+0.0%)
Hypothetical indexes used: none (the planner did not choose them)
-> Result: 0.0% of cost, rows 0
-- plan, <ms>
`},
		// The $5 of a literal is not a parameter: it neither gets a generic plan nor forbids analyze.
		{`{"sql":"SELECT * FROM events WHERE kind = 'costs $5' LIMIT 3","analyze":true}`, `Total cost <n>, estimated rows 1, actual rows 0, execution <ms>
-> Seq Scan on public.events: <n>% of time, rows 1 (actual 0), removed by filter 200k, filter: (events.kind = 'costs $5'::text)
   WARNING: sequential scan of ~200k rows returns ~0; an index on the filtered columns may help
-- plan, <ms>
`},
	} {
		test.Like(t, c.OK(t, "explain_query", tt.args), tt.want, tt.args)
	}
	test.Match(t, c.OK(t, "explain_query", `{"sql":"SELECT * FROM events ORDER BY payload","analyze":true}`),
		`^Total cost [\d.]+, estimated rows 200k, actual rows 200k, execution [\d.]+ m?s$`,
		`^-> Sort: [\d.]+% of time, rows 200k \(actual 200k\)\n   WARNING: sort spilled to disk \(\d+ MB\); raise work_mem or add an index that provides the order$`)
	// A CTE is read to its end, as the plan of an EXISTS is not.
	test.Contains(t, c.OK(t, "explain_query", `{"sql":"WITH w AS MATERIALIZED (SELECT * FROM events WHERE kind = 'none') SELECT count(*) FROM w","analyze":true}`),
		"WARNING: sequential scan of ~200k rows returns ~0;")
	test.Lacks(t, c.OK(t, "explain_query", `{"sql":"SELECT EXISTS (SELECT 1 FROM events WHERE payload IS NOT NULL)","analyze":true}`), "WARNING")
	// A position counts from the start of the caller's text, not of the EXPLAIN or the PREPARE around it.
	for _, where := range []string{"", " WHERE account_id = $1"} {
		test.Equal(t, c.Fails(t, "explain_query", `{"sql":"SELECT nme FROM events`+where+`"}`), "ERROR: column \"nme\" does not exist (SQLSTATE 42703)\nPOSITION: 8")
	}
}

func TestVerbose(t *testing.T) {
	c := testmcp.New(t, Register, testpg.RO(t))
	test.Match(t, c.OK(t, "explain_query", `{"sql":"SELECT id FROM events WHERE account_id = 42","verbose":true}`),
		`\ASeq Scan on public.events  \(cost=.*\n  Output: id\n  Filter: \(events.account_id = 42\)\n(.*\n)?-- plan, [\d.]+ m?s\n\z`)
	test.Match(t, c.OK(t, "explain_query", `{`+slow+`,"verbose":true,`+index+`}`),
		`\AWith hypothetical indexes: total cost [\d.]+ -> [\d.]+ \(-9[\d.]+%\)\nHypothetical indexes used: <\d+>btree_events_account_id_created_at\nLimit  \(cost=`,
		`->  Index Scan Backward using "<\d+>btree_events_account_id_created_at" on public.events `)

	long := strings.TrimSuffix(strings.Repeat("SELECT id FROM events WHERE kind = '"+strings.Repeat("x", 200)+"' UNION ALL ", 5), " UNION ALL ")
	small := testmcp.New(t, Register, "--max-bytes=1024", testpg.RO(t))
	for _, verbose := range []bool{false, true} {
		got := small.OK(t, "explain_query", map[string]any{"sql": long, "verbose": verbose})
		test.Match(t, got, `\n-- truncated \(1024-byte limit\)\n-- plan, [\d.]+ m?s\n\z`)
		if len(got) > 1024 {
			t.Errorf("verbose %v: %d bytes, more than --max-bytes", verbose, len(got))
		}
	}
}

// A call with analyze executes the query once, whatever the form of the answer.
func TestAnalyzeRunsOnce(t *testing.T) {
	c, admin := testmcp.New(t, Register, testpg.RO(t)), testpg.Conn(t, testpg.Admin(t))
	testpg.Exec(t, admin, "SELECT pg_stat_statements_reset()")
	const (
		sql   = "SELECT id AS ran_once FROM accounts"
		calls = "SELECT string_agg(calls || ' ' || query, E'\\n' ORDER BY query) FROM pg_stat_statements WHERE toplevel AND query LIKE '%ran_once%accounts'"
	)
	c.OK(t, "explain_query", map[string]any{"sql": sql, "analyze": true})
	test.Match(t, c.OK(t, "explain_query", map[string]any{"sql": sql, "analyze": true, "verbose": true}), `^Execution Time: `)
	test.Equal(t, testpg.Get[string](t, admin, calls),
		"1 EXPLAIN (FORMAT JSON, VERBOSE, ANALYZE, BUFFERS) "+sql+"\n1 EXPLAIN (FORMAT TEXT, VERBOSE, ANALYZE, BUFFERS) "+sql)
}

func TestUnrestricted(t *testing.T) {
	c := testmcp.New(t, Register, "--access-mode=unrestricted", testpg.Admin(t)) // pgdba_rw may not delete the orders
	test.Match(t, c.OK(t, "explain_query", `{"sql":"DELETE FROM orders WHERE status = 'failed'"}`), `^Total cost `)
	test.Equal(t, testpg.Get[int](t, testpg.Conn(t, testpg.Admin(t)), "SELECT count(*) FROM orders WHERE status = 'failed'"), 2500)
}

// pg_stat_statements writes interval '1 year' as `interval $1`: the text copied from get_top_queries must be
// explained with a generic plan, in both modes.
func TestGenericPlan(t *testing.T) {
	for _, mode := range []string{"restricted", "unrestricted"} {
		c := testmcp.New(t, Register, "--access-mode="+mode, testpg.RO(t))
		for _, where := range []string{
			"account_id = $1 ORDER BY created_at DESC LIMIT $2",
			"created_at < now() - interval $1",
			"created_at < now() - interval $1 day to second",
			"created_at < timestamptz $1",
		} {
			test.Match(t, c.OK(t, "explain_query", `{"sql":"SELECT id FROM events WHERE `+where+`"}`),
				`\ATotal cost [\d.]+, estimated rows [\d.k]+, generic plan \(\$n parameters\)\n-> (Parallel )?Seq Scan on public.events: `)
		}
	}
}

// The planner folds a STABLE call with constant arguments to estimate a selectivity, and an error on the folded
// value would carry it back: a plain explain refuses a SECURITY DEFINER function before planning. It never runs a
// VOLATILE one, which only analyze refuses.
func TestGate(t *testing.T) {
	dsn := testpg.Fresh(t, "CREATE FUNCTION peek() RETURNS text LANGUAGE sql STABLE SECURITY DEFINER AS $$ SELECT 'secret'::text $$",
		"CREATE FUNCTION roll() RETURNS int LANGUAGE sql VOLATILE AS 'SELECT 6'")
	const definer = "ERROR: restricted mode: peek() is SECURITY DEFINER, so it runs with the rights of its owner, " +
		"not those of the server's role; pass --allow-function peek to call it anyway"
	for _, tt := range []struct{ mode, args, want string }{
		{"restricted", `{"sql":"SELECT 1 WHERE peek()::int = 1"}`, definer},
		{"restricted", `{"sql":"SELECT 1 WHERE peek()::int = 1","verbose":true}`, definer},
		{"restricted", `{"sql":"SELECT peek()","analyze":true}`, definer},
		{"unrestricted", `{"sql":"SELECT peek()","analyze":true}`, "Total cost "},
		{"restricted", `{"sql":"SELECT roll()"}`, "Total cost "},
		{"restricted", `{"sql":"SELECT roll()","analyze":true}`, "ERROR: restricted mode: roll() is VOLATILE and was not reviewed"},
	} {
		got, _ := testmcp.New(t, Register, "--access-mode="+tt.mode, dsn).Call(t, "explain_query", tt.args)
		if !strings.HasPrefix(got, tt.want) {
			t.Errorf("%s %s: got %q, want %q", tt.mode, tt.args, got, tt.want)
		}
	}
	// This database has no hypopg either.
	version := testpg.Get[int](t, testpg.Conn(t, dsn), "SELECT current_setting('server_version_num')::int / 10000")
	test.Equal(t, testmcp.New(t, Register, dsn).Fails(t, "explain_query", `{`+slow+`,`+index+`}`),
		fmt.Sprintf("ERROR: hypothetical indexes need the hypopg extension: run CREATE EXTENSION hypopg (the server needs the postgresql-%d-hypopg package)", version))
}
