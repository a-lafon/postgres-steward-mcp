package indexadv

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

// on is an index on the table name of the schema public.
func on(name string, cols ...string) *candidate {
	return &candidate{Table: testTable(1, "r", "public", name, cols...), Cols: cols}
}

func TestRender(t *testing.T) {
	queries := append([]*query{
		{n: 1, Calls: 60, MeanMs: 12.5, SQL: "SELECT *\n  FROM events /* secret */\n WHERE a = $1", base: 3.8e10, final: 1e6},
		{n: 2, Calls: 50, MeanMs: 1200, SQL: "SELECT " + strings.Repeat("x", 293), base: 14658, final: 14658},
		{n: 3, Calls: 7, MeanMs: 5, SQL: "SELECT now()", base: 90000, final: 90000},
	}, slices.Repeat([]*query{{n: 4, Calls: 1, MeanMs: 1, SQL: "SELECT now()"}}, 8)...)
	res := result{
		Workload: true, Base: 38.146e9, Final: 800e6, Elapsed: 748 * time.Millisecond, Queries: queries,
		Picks:    []pick{{on("events", "account_id", "created_at"), 166 << 20, 1.449e9}, {on("orders", "account_id"), 33 << 20, 800e6}},
		Unserved: []unserved{{cand: on("orders", "status"), size: 5 << 20, qs: queries[1:3], qcost: []float64{100, 9000}, change: -0.003}},
		// The line on the unserved queries says more than the one on small indexes, and replaces it.
		BelowShare: true,
		All:        append(queries, &query{n: 12, skipped: errors.New("boom")}, &query{n: 13, skipped: errors.New(strings.Repeat("y", 300))}),
		Hidden:     2, Role: "ops\nteam", Partial: true,
	}
	const (
		head = "Workload cost 38B → 800M (-97.9%), 2 indexes, +199 MB, 748 ms\n#,cost_change,size,ddl\n"
		row1 = "1,-96.2%,166 MB,\"CREATE INDEX ON public.events (account_id, created_at);\"\n"
		row2 = "2,-1.7%,33 MB,CREATE INDEX ON public.orders (account_id);\n"
		hint = "Not recommended, small workload share: CREATE INDEX ON public.orders (status); Q2 -99.3%, Q3 -90.0%, workload -0.3%, 5.0 MB\n"
	)
	changes := "Per query: Q1 -100.0%, Q2 0.0% (unchanged), Q3 0.0% (unchanged)" + strings.Repeat(", Q4 0.0% (unchanged)", 8) + "\n"
	texts := "Q1 (calls 60, mean 12 ms): SELECT * FROM events WHERE a = $1\n" +
		"Q2 (calls 50, mean 1.2 s): SELECT " + strings.Repeat("x", 113) + "…[+180 chars]\n" +
		"Q3 (calls 7, mean 5 ms): SELECT now()\n" + strings.Repeat("Q4 (calls 1, mean 1 ms): SELECT now()\n", 7)
	end := "Skipped: Q12 (boom); Q13 (" + strings.Repeat("y", 200) + "…[+100 chars])\n" +
		"2 query texts hidden: grant pg_read_all_stats to ops\\nteam to analyze them\n" +
		"Stopped at the 30 s time budget: recommendations may be incomplete.\n"
	// What does not fit goes in this order.
	for _, want := range []string{
		head + row1 + row2 + changes + hint + texts + end,
		head + row1 + row2 + changes + texts + end,
		head + row1 + row2 + changes + end,
		head + row1 + changes + end,
		head + changes + end,
	} {
		test.Equal(t, render(res, len(want)), want)
	}
	test.Equal(t, render(res, 20), "Workload cost 38B ", "a cut inside the arrow, which takes 3 bytes")

	test.Equal(t, render(result{BelowShare: true, Queries: []*query{{n: 1, base: 4812, final: 8.4}}, Base: 4812, Final: 8.4,
		Elapsed: 1200 * time.Millisecond, Picks: []pick{{on("events", "kind"), 4613735, 8.4}}}, 10000),
		`Workload cost 4812.0 → 8.4 (-99.8%), 1 index, +4.4 MB, 1.2 s
#,cost_change,size,ddl
1,-99.8%,4.4 MB,CREATE INDEX ON public.events (kind);
Per query: Q1 -99.8%
Not recommended: other indexes would each lower the workload cost by less than 1%.
`)
}
