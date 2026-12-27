package indexadv

import (
	"fmt"
	"math"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

// The cost model knows every price, so that no statement runs. The search picked z, which serves Q1 only.
func TestFindUnserved(t *testing.T) {
	prices := []struct {
		weight float64
		with   map[string]float64 // the cost of the query with z and one more index, when this one changes it
	}{
		{1, map[string]float64{"z": 10, "no total": math.Inf(1)}},
		{1, map[string]float64{"a": 20, "b": 30, "c": 40}},
		{1, map[string]float64{"a": 10}},             // on the line of Q2
		{1, map[string]float64{"b": 50}},             // exactly half of 100
		{1, map[string]float64{"c": 40}},             // as good as b for the workload, but found after it: the line that is cut
		{1, map[string]float64{"d": 45, "late": 45}}, // the first of equals
		{2, map[string]float64{"d": 35}},
		{2, map[string]float64{"late": 51, "too large": 1, "unusable": 1, "no plan": math.Inf(1), "no total": 2}},
	}
	for missing, want := range map[string]string{
		"":      "d: Q6 45, Q7 70, workload -0.185\na: Q2 20, Q3 10, workload -0.170\nb: Q4 50, workload -0.120\n",
		"4|c|z": "a: Q2 20, Q3 10, workload -0.170\npartial",
		"d":     "a: Q2 20, Q3 10, workload -0.170\nb: Q4 50, workload -0.120\nc: Q5 40, workload -0.120\npartial",
		"1|b|z": "a: Q2 20, Q3 10, workload -0.170\npartial",
	} {
		// The deadline is past: a price or a size that is missing cannot be asked any more.
		m := &costModel{costs: map[string]float64{}, sizes: map[string]int64{"z": 10, "a": 1, "b": 1, "c": 1, "d": 90, "late": 1,
			"too large": 91, "unusable": math.MaxInt64, "no plan": 1, "no total": 1}}
		var cands []*candidate
		for _, key := range []string{"a", "b", "c", "d", "z", "late", "too large", "unusable", "no plan", "no total"} {
			cands = append(cands, &candidate{Table: &table{}, key: key})
		}
		res := result{Base: 1000, Picks: []pick{{cand: cands[4], size: 10}}}
		for i, p := range prices {
			alone := 100.0
			if with, ok := p.with["z"]; ok {
				alone = with
			}
			q := &query{n: i + 1, Weight: p.weight, base: p.weight * 100, final: p.weight * alone}
			m.queries = append(m.queries, q)
			for _, c := range cands {
				price, ok := p.with[c.key]
				if !ok {
					price = alone
				}
				m.costs[fmt.Sprintf("%d|%s|z", q.n, c.key)] = price
			}
			res.Final += q.final
		}
		res.Queries = m.queries
		delete(m.costs, missing)
		delete(m.sizes, missing)

		test.NoErr(t, findUnserved(t.Context(), m, &res, cands, 100))
		got := ""
		for _, u := range res.Unserved {
			got += u.cand.key + ": "
			for i, q := range u.qs {
				got += fmt.Sprintf("Q%d %v, ", q.n, u.qcost[i])
			}
			got += fmt.Sprintf("workload %.3f\n", u.change)
		}
		if res.Partial {
			got += "partial"
		}
		test.Equal(t, got, want, "without ", missing)
	}
}
