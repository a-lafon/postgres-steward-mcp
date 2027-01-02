package explain

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/format"
	"github.com/a-lafon/postgres-steward-mcp/internal/hypo"
	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testmcp"
)

func TestInputSchema(t *testing.T) {
	schema := testmcp.New(t, Register, testmcp.NoDB).Tools(t)[0].InputSchema.(map[string]any)
	test.Equal(t, slices.Sorted(maps.Keys(schema["properties"].(map[string]any))), []string{"analyze", "hypothetical_indexes", "sql", "verbose"})
	test.Equal(t, schema["required"], any([]any{"sql"}))
}

// The server has no database to reach: a refused argument costs no round trip, and a call that passes every check of
// its arguments fails to connect.
func TestRefusals(t *testing.T) {
	const (
		accepted = "ERROR: cannot connect to the database: "
		index    = `"hypothetical_indexes":[{"table":"events","columns":["a"]}]`
	)
	for _, tt := range []struct{ mode, args, want string }{
		{"restricted", `{"sql":"SELECT 1"}`, accepted},
		{"restricted", `{"sql":"SELECT 1","nope":1}`, `ERROR: invalid arguments: unknown field "nope"`},
		{"restricted", `{"sql":"SELEC","analyze":true,` + index + `}`, "ERROR: analyze cannot be combined with hypothetical indexes"},
		{"restricted", `{"sql":"SELEC","hypothetical_indexes":[{"table":"events","columns":["lower(a)"]}]}`,
			`ERROR: invalid hypothetical index: column "lower(a)" is not a valid identifier`},
		// Whether hypopg is there comes before the statement.
		{"restricted", `{"sql":"SELEC",` + index + `}`, accepted},
		{"restricted", `{"sql":"SELEC 1"}`, "ERROR: syntax error: "},
		{"unrestricted", `{"sql":"SELECT 1; SELECT 2"}`, "ERROR: explain_query takes exactly one statement"},
		{"restricted", `{"sql":"EXPLAIN SELECT 1"}`, "ERROR: pass the query without EXPLAIN; use the analyze and verbose parameters instead"},
		{"unrestricted", `{"sql":"EXPLAIN SELECT 1"}`, "ERROR: pass the query without EXPLAIN; use the analyze and verbose parameters instead"},
		{"unrestricted", `{"sql":"UPDATE orders SET status = 'x'","analyze":true}`,
			"ERROR: analyze is only allowed on SELECT, VALUES, TABLE or WITH … SELECT queries"},
		{"restricted", `{"sql":"DELETE FROM orders"}`,
			"ERROR: restricted mode: DELETE statements are not allowed (allowed: SELECT, VALUES, TABLE, WITH, EXPLAIN, SHOW); this server is read-only: ask the user to run the EXPLAIN themselves"},
		{"restricted", `{"sql":"SHOW work_mem"}`, "ERROR: restricted mode: only SELECT, VALUES, TABLE or WITH … SELECT queries can be explained"},
		{"restricted", `{"sql":"SELECT * FROM pg_read_file('/etc/passwd')"}`, "ERROR: restricted mode: function pg_read_file() is not allowed"},
		{"restricted", `{"sql":"SELECT query FROM pg_stat_activity"}`,
			"ERROR: restricted mode: pg_stat_activity is not allowed, since query texts carry the values of other sessions; analyze_locks shows the lock waits"},
		{"restricted", `{"sql":"SELECT $1","analyze":true}`, "ERROR: analyze is not possible with $n parameters; replace them with values"},
	} {
		got := testmcp.New(t, Register, "--access-mode="+tt.mode, testmcp.NoDB).Fails(t, "explain_query", tt.args)
		if !strings.HasPrefix(got, tt.want) {
			t.Errorf("%s: got %q, want %q", tt.args, got, tt.want)
		}
	}
}

// The agent is sent back to the user only when EXPLAIN takes the statement, and neither a denied function nor a read of
// other sessions' query texts is what was refused.
func TestValidateAskUserHint(t *testing.T) {
	const hint = "; this server is read-only: ask the user to run the EXPLAIN themselves"
	c := testmcp.New(t, Register, testmcp.NoDB)
	for args, want := range map[string]bool{
		`{"sql":"DELETE FROM orders"}`:                                         true,
		`{"sql":"WITH d AS (DELETE FROM orders RETURNING *) SELECT * FROM d"}`: true,
		`{"sql":"SELECT * INTO o2 FROM orders"}`:                               true,
		`{"sql":"SELECT * FROM orders FOR UPDATE"}`:                            true,
		`{"sql":"SELECT * FROM orders FOR UPDATE","analyze":true}`:             false, // a read-only transaction cannot run it
		`{"sql":"VACUUM orders"}`:                                              false, // EXPLAIN does not take it
		`{"sql":"SELECT pg_read_file('/etc/passwd')"}`:                         false,
		`{"sql":"SELECT query FROM pg_stat_activity"}`:                         false,
	} {
		got := c.Fails(t, "explain_query", args)
		test.Equal(t, strings.HasSuffix(got, hint), want, args)
		test.Contains(t, got, "ERROR: restricted mode: ") // refused, not sent to the database
	}
}

// report renders the nodes of a plan as explain_query does once it has read the sizes of the tables.
func report(root *hypo.Node, analyze bool) string {
	s := summary{Plan: &hypo.Plan{Root: root}, Analyze: analyze, Nodes: weigh(root, analyze)}
	addWarnings(s.Nodes, analyze, map[string]float64{"public.events": 200000, "public.tenk": 10000, "public.small": 9999})
	_, nodes, _ := strings.Cut(renderSummary(s, 10000), "\n")
	return nodes
}

func TestNodes(t *testing.T) {
	// appendOf is a plan of n scans of the same cost under a root that adds nothing to it.
	appendOf := func(n int) *hypo.Node {
		scan := &hypo.Node{NodeType: "Seq Scan", TotalCost: 10, PlanRows: 1}
		return &hypo.Node{NodeType: "Append", TotalCost: 10 * float64(n), Plans: slices.Repeat([]*hypo.Node{scan}, n)}
	}
	for _, tt := range []struct {
		name string
		root *hypo.Node
		want string
	}{
		{"details", &hypo.Node{NodeType: "Hash Join", JoinType: "Inner", HashCond: "h", MergeCond: "m", JoinFilter: "j",
			TotalCost: 100, PlanRows: 1200, Plans: []*hypo.Node{{NodeType: "Index Scan", ScanDirection: "Backward", Index: "<1>btree_events_a",
				Schema: "public", Relation: "events", IndexCond: strings.Repeat("x", 150), TotalCost: 70, PlanRows: 20}}},
			"-> Index Scan Backward using <1>btree_events_a on public.events: 70.0% of cost, rows 20, index cond: " + strings.Repeat("x", 120) + "…[+30 chars]\n" +
				"-> Hash Join (Inner): 30.0% of cost, rows 1.2k, hash cond: h, merge cond: m, join filter: j"},
		{"a name cannot forge a line", &hypo.Node{NodeType: "Seq Scan", Schema: "s", Relation: "t\n-> forged", TotalCost: 1, PlanRows: 1},
			`-> Seq Scan on s.t\n-> forged: 100.0% of cost, rows 1`},
		{"five nodes of 10% at most", appendOf(10), strings.TrimSpace(strings.Repeat("-> Seq Scan: 10.0% of cost, rows 1\n", 5))},
		{"no node of 10%: the first alone", appendOf(20), "-> Seq Scan: 5.0% of cost, rows 1"},
		// The Limit costs less than what is below it, and the rows of a parallel scan are those of one process of three.
		{"limit over a parallel scan", &hypo.Node{NodeType: "Limit", TotalCost: 5, Plans: []*hypo.Node{
			{NodeType: "Gather", WorkersPlanned: 2, TotalCost: 100, PlanRows: 300, Plans: []*hypo.Node{
				{NodeType: "Seq Scan", ParallelAware: true, TotalCost: 90, PlanRows: 100}}}}},
			"-> Parallel Seq Scan: 90.0% of cost, rows 300\n-> Gather: 10.0% of cost, rows 300"},
	} {
		t.Run(tt.name, func(t *testing.T) { test.Equal(t, report(tt.root, false), tt.want) })
	}
}

// PostgreSQL gives the cost of one run of the inner side of a nested loop and of a subquery, and puts the cost of all of
// them in the node above. Each plan costs 1000, of which 10 for the scan of orders.
func TestRepeatedNodes(t *testing.T) {
	orders := &hypo.Node{NodeType: "Seq Scan", Relation: "orders", ParentRelationship: "Outer", TotalCost: 10, PlanRows: 50}
	items := func(relationship string, cost float64) *hypo.Node {
		return &hypo.Node{NodeType: "Seq Scan", Relation: "items", ParentRelationship: relationship, SubplanName: "SubPlan 1", TotalCost: cost, PlanRows: 4}
	}
	sort := &hypo.Node{NodeType: "Sort", ParentRelationship: "Inner", TotalCost: 18, PlanRows: 4, Plans: []*hypo.Node{items("Outer", 16)}}
	kept := &hypo.Node{NodeType: "Materialize", ParentRelationship: "Inner", TotalCost: 18, PlanRows: 4, Plans: []*hypo.Node{items("Outer", 18)}}
	for _, tt := range []struct {
		name string
		root *hypo.Node
		want string // node and share of each line
	}{
		{"inner side of a nested loop, with what is below it", &hypo.Node{NodeType: "Nested Loop", Plans: []*hypo.Node{orders, sort}}, "items 80.0% Sort 10.0%"},
		{"never more than the node above has left", &hypo.Node{NodeType: "Nested Loop", Plans: []*hypo.Node{orders, items("Inner", 500)}}, "items 99.0%"},
		{"a hash join reads its inner side once", &hypo.Node{NodeType: "Hash Join", Plans: []*hypo.Node{orders, items("Inner", 18)}}, "Hash Join 97.2%"},
		{"a Materialize keeps its rows", &hypo.Node{NodeType: "Nested Loop", Plans: []*hypo.Node{orders, kept}}, "Nested Loop 97.2%"},
		{"subquery in a filter: for every row read", &hypo.Node{NodeType: "Seq Scan", Filter: "((SubPlan 1) > 5)", PlanRows: 2, Plans: []*hypo.Node{items("SubPlan", 18)}}, "items 100.0%"},
		{"subquery in the output: for every row returned", &hypo.Node{NodeType: "Seq Scan", Output: []string{"id", "(SubPlan 1)"}, PlanRows: 20, Plans: []*hypo.Node{items("SubPlan", 18)}}, "Seq Scan 64.0% items 36.0%"},
		{"hashed subquery: once", &hypo.Node{NodeType: "Seq Scan", Filter: "(NOT (hashed SubPlan 1))", PlanRows: 2, Plans: []*hypo.Node{items("SubPlan", 180)}}, "Seq Scan 82.0% items 18.0%"},
	} {
		tt.root.TotalCost = 1000
		var got []string
		for _, s := range weigh(tt.root, false) {
			got = append(got, cmp.Or(s.Node.Relation, s.Node.NodeType), format.Percent(s.Share))
		}
		test.Equal(t, strings.Join(got, " "), tt.want, tt.name)
	}
}

// ran gives n its real figures: rows and ms are those of one loop.
func ran(n hypo.Node, rows, loops, ms float64) *hypo.Node {
	n.ActualRows, n.Loops, n.ActualTotalMs = rows, loops, ms
	return &n
}

func TestAnalyzedNodes(t *testing.T) {
	inner := ran(hypo.Node{NodeType: "Index Scan", PlanRows: 3}, 3, 10, 2)
	test.Equal(t, report(ran(hypo.Node{NodeType: "Nested Loop", PlanRows: 30, Plans: []*hypo.Node{inner}}, 30, 1, 30), true),
		"-> Index Scan: 66.7% of time, rows 3 (actual 30)\n-> Nested Loop: 33.3% of time, rows 30 (actual 30)")
	// PostgreSQL gives the rows that a filter removes per loop too.
	test.Equal(t, report(ran(hypo.Node{NodeType: "Seq Scan", RowsRemovedByFilter: new(19600.0)}, 400, 50, 1), true),
		"-> Seq Scan: 100.0% of time, rows 0 (actual 20k), removed by filter 980k\n"+
			"   WARNING: row estimate off by 400x (estimated 0, actual 400 per loop); statistics may be stale")
}

// A node that ends before it has returned all its rows, as below a LIMIT, tells nothing of the rows that match.
func TestStoppedNodes(t *testing.T) {
	const few, off = "sequential scan of", "row estimate off"
	scan := func(relationship string, planned, actual float64) *hypo.Node {
		return ran(hypo.Node{NodeType: "Seq Scan", ParentRelationship: relationship, Schema: "public", Relation: "events", Filter: "(a = 1)", PlanRows: planned}, actual, 1, 10)
	}
	above := func(n hypo.Node, rows float64, plans ...*hypo.Node) *hypo.Node {
		n.Plans = plans
		n.PlanRows = cmp.Or(n.PlanRows, rows)
		return ran(n, rows, 1, 10)
	}
	limit := hypo.Node{NodeType: "Limit", PlanRows: 20}
	whole := scan("InitPlan", 50000, 5)
	whole.Output = []string{"id"}
	for _, tt := range []struct {
		name string
		root *hypo.Node
		want []string // the warnings
	}{
		{"limit reached", above(limit, 20, scan("Outer", 50000, 20)), nil},
		{"limit not reached: all the rows are read", above(limit, 3, scan("Outer", 50000, 3)), []string{few, off}},
		{"more rows than estimated, in spite of the limit", above(limit, 20, above(hypo.Node{NodeType: "Unique"}, 20, scan("Outer", 50, 900))), []string{few, off}},
		{"few rows match: the limit changes nothing", above(limit, 20, scan("Outer", 90, 20)), []string{few}},
		{"a sort reads them all", above(limit, 20, above(hypo.Node{NodeType: "Sort"}, 20, scan("Outer", 50000, 30))), []string{few, off}},
		{"so does a hash aggregate", above(limit, 20, above(hypo.Node{NodeType: "Aggregate", Strategy: "Hashed"}, 20, scan("Outer", 50000, 30))), []string{few, off}},
		{"not a sorted one", above(limit, 20, above(hypo.Node{NodeType: "Aggregate", Strategy: "Sorted"}, 20, scan("Outer", 50000, 30))), nil},
		{"semi join: one match per row", above(hypo.Node{NodeType: "Nested Loop", JoinType: "Semi"}, 1, scan("Inner", 50000, 1)), nil},
		{"inner join: every match", above(hypo.Node{NodeType: "Nested Loop", JoinType: "Inner"}, 1, scan("Inner", 50000, 1)), []string{few, off}},
		{"EXISTS", above(hypo.Node{NodeType: "Result"}, 1, scan("InitPlan", 50000, 1)), nil},
		{"CTE, ARRAY or NOT IN: every row", above(hypo.Node{NodeType: "Result"}, 1, whole), []string{few, off}},
	} {
		var got []string
		for line := range strings.Lines(report(tt.root, true)) {
			if _, warning, ok := strings.Cut(line, "WARNING: "); ok {
				got = append(got, warning)
			}
		}
		test.Equal(t, len(got), len(tt.want), tt.name, " ", got)
		for i, want := range tt.want {
			test.Contains(t, got[i], want)
		}
	}
}

func TestUsedIndexes(t *testing.T) {
	before := &hypo.Plan{Root: &hypo.Node{TotalCost: 5512.34}}
	after := &hypo.Plan{Indexes: []string{"<1>a", "<2>b", "<3>c"}, Root: &hypo.Node{TotalCost: 82.1, Plans: []*hypo.Node{{Index: "<3>c"}, {Index: "<1>a"}}}}
	test.Equal(t, hypoLines(before, after), []string{"With hypothetical indexes: total cost 5512.34 -> 82.10 (-98.5%)", "Hypothetical indexes used: <1>a, <3>c"})
}

// The line "-- plan, <duration>" is added after the cut: 40 bytes of the limit are left for it.
func TestCutLeavesRoomForTheFooter(t *testing.T) {
	nodes := slices.Repeat([]shown{{Node: &hypo.Node{NodeType: "Result"}}}, 20)
	s := summary{Plan: &hypo.Plan{Root: &hypo.Node{}}, Nodes: nodes}
	for _, got := range []string{renderSummary(s, 200), renderVerbose(strings.Repeat("x\n", 200), nil, nil, 200)} {
		if !strings.HasSuffix(got, "\n-- truncated (200-byte limit)") || len(got) > 160 {
			t.Errorf("%d bytes, want at most 160:\n%s", len(got), got)
		}
	}
}

func TestWarnings(t *testing.T) {
	scan := func(table string, rows float64) hypo.Node {
		return hypo.Node{NodeType: "Seq Scan", Schema: "public", Relation: table, Filter: "(a = 1)", PlanRows: rows}
	}
	parallel := func(n hypo.Node) hypo.Node { n.ParallelAware = true; return n }
	join := func(rows float64) hypo.Node { return hypo.Node{NodeType: "Hash Join", PlanRows: rows} }
	sort := hypo.Node{NodeType: "Sort", PlanRows: 5, SortSpaceType: "Disk", SortSpaceUsedKB: 2048}
	for _, tt := range []struct {
		node hypo.Node
		rows float64 // actual rows of one of the loops, 0 without analyze
		n    float64 // loops
		want string
	}{
		{scan("events", 17), 0, 0, "sequential scan of ~200k rows returns ~17; an index on the filtered columns may help"},
		{scan("tenk", 100), 0, 0, "sequential scan of ~10k rows returns ~100; an index on the filtered columns may help"},
		{scan("tenk", 101), 0, 0, ""}, // more than 1% of the table
		{scan("small", 1), 0, 0, ""},  // less than 10,000 rows
		{hypo.Node{NodeType: "Seq Scan", Schema: "public", Relation: "events", PlanRows: 17}, 0, 0, ""}, // no filter
		{scan("events", 2100), 1990, 1, "sequential scan of ~200k rows returns ~2.0k; an index on the filtered columns may help"},
		// Each of 50 loops reads the whole table, while those of a parallel scan share one read.
		{scan("tenk", 90), 90, 50, "sequential scan of ~10k rows returns ~90 per loop; an index on the filtered columns may help"},
		{parallel(scan("tenk", 90)), 90, 3, ""},
		{scan("events", 17), 90000, 1, "row estimate off by 5294x (estimated 17, actual 90k); statistics may be stale (ANALYZE public.events)"},
		{join(10), 100, 1, "row estimate off by 10x (estimated 10, actual 100); statistics may be stale"},
		{join(11), 100, 1, ""}, // less than 10 times
		{join(1), 99, 1, ""},   // less than 100 rows
		{join(1000), 0, 1, "row estimate off by 1000x (estimated 1.0k, actual 0); statistics may be stale"},
		// Estimated and actual rows are both per loop.
		{join(1), 1, 5000, ""},
		{join(1), 1000, 5000, "row estimate off by 1000x (estimated 1, actual 1.0k per loop); statistics may be stale"},
		{sort, 5, 1, "sort spilled to disk (2.0 MB); raise work_mem or add an index that provides the order"},
	} {
		_, got, _ := strings.Cut(report(ran(tt.node, tt.rows, tt.n, 1), tt.n > 0), "\n   WARNING: ")
		test.Equal(t, got, tt.want, tt.node.NodeType, " ", tt.node.Relation, " ", tt.node.PlanRows)
	}
}
