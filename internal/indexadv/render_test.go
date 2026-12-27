package indexadv

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

// on is an index on the table name of the schema public.
func on(name string, cols ...string) candidate {
	c := candidate{Table: &table{Quoted: "public." + name}}
	for _, col := range cols {
		c.Cols = append(c.Cols, &column{Quoted: col})
	}
	return c
}

func TestRender(t *testing.T) {
	filler := &query{Label: "Qn", Calls: 1, MeanMs: 1, SQL: "SELECT now()"}
	res := result{
		Kind: recommended, Workload: true, Base: 38.146e9, Final: 800e6, Elapsed: 748 * time.Millisecond,
		Picks: []pick{{on("events", "account_id", "created_at"), 166 << 20, 1.449e9}, {on("orders", "account_id"), 33 << 20, 800e6}},
		Queries: append([]*query{
			{Label: "Q1", Calls: 60, MeanMs: 12.5, SQL: "SELECT *\n  FROM events /* secret */\n WHERE a = $1"},
			{Label: "Q2", Calls: 50, MeanMs: 1200, SQL: "SELECT " + strings.Repeat("x", 293)},
			{Label: "Q3", Calls: 7, MeanMs: 5, SQL: "SELECT now()"},
		}, slices.Repeat([]*query{filler}, 8)...),
		BaseQ:    append([]float64{3.8e10, 14658, 90000}, make([]float64, 8)...),
		FinalQ:   append([]float64{1e6, 14658, 90000}, make([]float64, 8)...),
		Unserved: []unserved{{cand: on("orders", "status"), size: 5 << 20, qs: []int{1, 2}, qcost: []float64{100, 9000}, change: -0.003}},
		// The line on the unserved queries says more than the one on small indexes, and replaces it.
		BelowShare: true,
		Skipped:    []skip{{"Q12", "boom"}, {"Q13", strings.Repeat("y", 300)}},
		Hidden:     2, Role: "ops\nteam", Partial: true,
	}
	const (
		head = "Workload cost 38B → 800M (-97.9%), 2 indexes, +199 MB, 748 ms\n#,cost_change,size,ddl\n"
		row1 = "1,-96.2%,166 MB,\"CREATE INDEX ON public.events (account_id, created_at);\"\n"
		row2 = "2,-1.7%,33 MB,CREATE INDEX ON public.orders (account_id);\n"
		hint = "Not recommended, small workload share: CREATE INDEX ON public.orders (status); Q2 -99.3%, Q3 -90.0%, workload -0.3%, 5.0 MB\n"
	)
	changes := "Per query: Q1 -100.0%, Q2 0.0% (unchanged), Q3 0.0% (unchanged)" + strings.Repeat(", Qn 0.0% (unchanged)", 8) + "\n"
	texts := "Q1 (calls 60, mean 12 ms): SELECT * FROM events WHERE a = $1\n" +
		"Q2 (calls 50, mean 1.2 s): SELECT " + strings.Repeat("x", 113) + "…[+180 chars]\n" +
		"Q3 (calls 7, mean 5 ms): SELECT now()\n" + strings.Repeat("Qn (calls 1, mean 1 ms): SELECT now()\n", 7)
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

	test.Equal(t, render(result{Kind: recommended, BelowShare: true, Queries: []*query{{Label: "Q1", SQL: "SELECT 1"}}, BaseQ: []float64{4812}, FinalQ: []float64{8.4},
		Base: 4812, Final: 8.4, Elapsed: 1200 * time.Millisecond, Picks: []pick{{on("events", "kind"), 4613735, 8.4}}}, 10000),
		`Workload cost 4812.0 → 8.4 (-99.8%), 1 index, +4.4 MB, 1.2 s
#,cost_change,size,ddl
1,-99.8%,4.4 MB,CREATE INDEX ON public.events (kind);
Per query: Q1 -99.8%
Not recommended: other indexes would each lower the workload cost by less than 1%.
`)
}
