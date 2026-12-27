package indexadv

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
)

const (
	// servedCut is the share of its base cost a query must be brought down to, at most, to count as served: a
	// query the picks leave above it is unserved.
	servedCut = 0.5
	// maxUnserved is the number of unserved-query lines rendered.
	maxUnserved = 3
)

// unserved is a candidate the search did not select that serves at least one query the picks leave unserved.
type unserved struct {
	cand   *candidate
	size   int64
	qs     []*query  // the queries it serves
	qcost  []float64 // their weighted cost with the candidate added to the picks
	change float64   // workload cost change when added to the picks, relative to the base cost
}

// findUnserved adds to res the candidates that serve best the queries the picks leave above servedCut of their base
// cost: the maxUnserved ones that lower the workload cost most.
func findUnserved(ctx context.Context, m *costModel, res *result, cands []*candidate, maxBytes int64) error {
	set, used := indexes(res.Picks)
	var found []unserved
	for _, q := range res.Queries {
		if q.final <= servedCut*q.base {
			continue
		}
		best, err := serve(ctx, m, q, set, cands, maxBytes-used)
		if errors.Is(err, errBudget) {
			res.Partial = true
			break
		}
		if err != nil {
			return err
		}
		if best.cand == nil {
			continue
		}
		i := slices.IndexFunc(found, func(u unserved) bool { return u.cand.key == best.cand.key })
		if i < 0 {
			i = len(found)
			found = append(found, unserved{cand: best.cand, size: best.size})
		}
		found[i].qs = append(found[i].qs, q)
		found[i].qcost = append(found[i].qcost, best.cost)
	}
	for _, u := range found {
		total, err := m.total(ctx, append(slices.Clone(set), u.cand))
		if errors.Is(err, errBudget) {
			res.Partial = true
			break
		}
		if err != nil {
			return err
		}
		if !math.IsInf(total, 1) {
			u.change = (total - res.Final) / res.Base
			res.Unserved = append(res.Unserved, u)
		}
	}
	slices.SortStableFunc(res.Unserved, func(a, b unserved) int { return cmp.Compare(a.change, b.change) })
	res.Unserved = res.Unserved[:min(maxUnserved, len(res.Unserved))]
	return nil
}

// serve returns the candidate that lowers the weighted cost of q most when added to the picks, provided it brings it
// to servedCut of its base cost or less, is not a pick and fits in left bytes.
func serve(ctx context.Context, m *costModel, q *query, picks, cands []*candidate, left int64) (best pick, err error) {
	for _, c := range cands {
		if slices.ContainsFunc(picks, func(p *candidate) bool { return p.key == c.key }) {
			continue
		}
		cost, err := m.queryCost(ctx, q, append(slices.Clone(picks), c))
		if err != nil {
			return pick{}, err
		}
		cost *= q.Weight
		if cost > servedCut*q.base || best.cand != nil && cost >= best.cost {
			continue
		}
		size, err := m.size(ctx, c)
		if err != nil {
			return pick{}, err
		}
		if size <= left {
			best = pick{c, size, cost}
		}
	}
	return best, nil
}
