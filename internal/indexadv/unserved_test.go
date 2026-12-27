package indexadv

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

// The cost model knows every price, so that no statement runs. The search picked z, which serves Q1 only.
func TestFindUnserved(t *testing.T) {
	prices := []struct {
		weight float64
		with   map[string]float64 // the cost of the query with z and one more index, when this one changes it
	}{
		{1, map[string]float64{"z": 10, "no total": math.NaN()}},
		{1, map[string]float64{"a": 20, "b": 30, "c": 40}},
		{1, map[string]float64{"a": 10}},             // on the line of Q2
		{1, map[string]float64{"b": 50}},             // exactly half of 100
		{1, map[string]float64{"c": 40}},             // as good as b for the workload, but found after it: the line that is cut
		{1, map[string]float64{"d": 45, "late": 45}}, // the first of equals
		{2, map[string]float64{"d": 35}},
		{2, map[string]float64{"late": 51, "too large": 1, "unusable": 1, "no plan": math.NaN(), "no total": 2}},
	}
	for missing, want := range map[string]string{
		"":      "d [5 6] [45 70] -0.185\na [1 2] [20 10] -0.170\nb [3] [50] -0.120\n",
		"3|c|z": "a [1 2] [20 10] -0.170\npartial",
		"d":     "a [1 2] [20 10] -0.170\nb [3] [50] -0.120\nc [4] [40] -0.120\npartial",
		"0|b|z": "a [1 2] [20 10] -0.170\npartial",
	} {
		m := newCostModel(nil, nil, time.Unix(0, 0))
		m.guarded = true // past the deadline: a price or a size that is missing cannot be asked any more
		m.sizes = map[string]int64{"z": 10, "a": 1, "b": 1, "c": 1, "d": 90, "late": 1, "too large": 91, "unusable": -1, "no plan": 1, "no total": 1}
		var cands []candidate
		for _, key := range []string{"a", "b", "c", "d", "z", "late", "too large", "unusable", "no plan", "no total"} {
			cands = append(cands, candidate{Table: &table{}, key: key})
		}
		res := result{Base: 1000, Picks: []pick{{cand: cands[4], size: 10}}}
		for i, p := range prices {
			q := &query{idx: i, Weight: p.weight}
			m.queries = append(m.queries, q)
			alone := 100.0
			if with, ok := p.with["z"]; ok {
				alone = with
			}
			for _, c := range cands {
				price, ok := p.with[c.key]
				if !ok {
					price = alone
				}
				m.memo[fmt.Sprintf("%d|%s|z", i, c.key)] = price
			}
			res.BaseQ, res.FinalQ = append(res.BaseQ, p.weight*100), append(res.FinalQ, p.weight*alone)
			res.Final += p.weight * alone
		}
		res.Queries = m.queries
		delete(m.memo, missing)
		delete(m.sizes, missing)

		us, partial, err := findUnserved(t.Context(), m, res, cands, 100)
		test.NoErr(t, err)
		got := ""
		for _, u := range us {
			got += fmt.Sprintf("%s %v %v %.3f\n", u.cand.key, u.qs, u.qcost, u.change)
		}
		if partial {
			got += "partial"
		}
		test.Equal(t, got, want, "without ", missing)
	}
}
