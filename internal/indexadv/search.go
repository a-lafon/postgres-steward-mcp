package indexadv

import (
	"errors"
	"math"
	"slices"
)

const (
	// minGain is the least relative cost reduction an added index must bring.
	minGain = 0.10
	// minShare is the least reduction an added index must bring, as a share of the cost of the workload without
	// any index. It only bites from the second index on: the first one already needs minGain of that same cost.
	minShare = 0.01
	// extendTol is how much more than the selected index a wider index with the same leading columns may cost
	// and still replace it, as a relative cost excess.
	extendTol = 0.02
	// spaceWeight is crystaldba's alpha: objective = ln(cost) + spaceWeight * ln(space).
	spaceWeight = 2.0
)

// search is the greedy index selection of crystaldba's DTA. Its cost and size functions return errBudget when the
// time budget is spent.
type search struct {
	cost     func(set []*candidate) (float64, error)
	size     func(c *candidate) (int64, error)
	base     float64 // cost of the workload without any index
	baseSize int64   // size of the candidate tables
	maxBytes int64   // budget for the sum of the index sizes
}

// pick is one selected index with the workload cost once it is added.
type pick struct {
	cand *candidate
	size int64
	cost float64
}

// indexes returns the indexes of the picks and the sum of their sizes.
func indexes(picks []pick) (set []*candidate, size int64) {
	for _, p := range picks {
		set = append(set, p.cand)
		size += p.size
	}
	return set, size
}

func objective(cost float64, space int64) float64 {
	return math.Log(cost) + spaceWeight*math.Log(float64(space))
}

// run adds, one at a time, the candidate that keeps the size budget, lowers the cost by at least minGain, and
// gives a better objective with a larger gain than the best so far; an index after the first must also lower the
// cost by minShare of the base cost. The selected index is then widened (see widen). The search stops when
// none qualifies. small is true when it ended with a candidate that the minShare rule alone refused. With errBudget,
// the picks are the ones selected in time.
func (s search) run(cands []*candidate) (picks []pick, small bool, err error) {
	chosen := map[*candidate]bool{}
	for cost := s.base; cost > 0; {
		_, used := indexes(picks)
		before := objective(cost, s.baseSize+used)
		best, bestGain, bestObj := pick{}, 0.0, before
		small = false
		for _, c := range cands {
			if chosen[c] {
				continue
			}
			p, err := s.try(picks, c)
			if err != nil {
				return picks, small, err
			}
			gain := (cost - p.cost) / cost
			if gain < minGain {
				continue
			}
			obj := objective(p.cost, s.baseSize+used+p.size)
			if (cost-p.cost)/s.base < minShare {
				small = small || obj < before
			} else if obj < bestObj && gain > bestGain {
				best, bestGain, bestObj = p, gain, obj
			}
		}
		if best.cand == nil {
			break
		}
		if best, err = s.widen(cands, chosen, picks, best); err != nil {
			return nil, false, err
		}
		picks = append(picks, best)
		cost = best.cost
	}
	return picks, small, nil
}

// try prices c on top of the picks. An index over the size budget has an infinite cost, as one that EXPLAIN refuses.
func (s search) try(picks []pick, c *candidate) (pick, error) {
	set, used := indexes(picks)
	size, err := s.size(c)
	if err != nil || size > s.maxBytes-used {
		return pick{cost: math.Inf(1)}, err
	}
	cost, err := s.cost(append(set, c))
	return pick{c, size, cost}, err
}

// widen replaces p, while one qualifies, by a candidate that widens it: same table, p's columns as leading columns,
// more columns that one query of the workload uses together, within the size budget and costing at most extendTol more
// than p. Among them it takes the cheapest, the first in evaluation order on a tie. Such an index serves the conditions
// and the ordering of the queries that p only partly serves, at a cost the planner does not tell apart. The narrower
// ones are never offered again. The end of the time budget leaves p as it is.
func (s search) widen(cands []*candidate, chosen map[*candidate]bool, picks []pick, p pick) (pick, error) {
	for {
		chosen[p.cand] = true
		wider := pick{cost: math.Inf(1)}
		for _, c := range cands {
			n := len(p.cand.Cols)
			if chosen[c] || !c.together || c.Table != p.cand.Table || len(c.Cols) <= n || !slices.Equal(c.Cols[:n], p.cand.Cols) {
				continue
			}
			w, err := s.try(picks, c)
			if errors.Is(err, errBudget) {
				return p, nil
			}
			if err != nil {
				return p, err
			}
			if w.cost <= p.cost*(1+extendTol) && w.cost < wider.cost {
				wider = w
			}
		}
		if wider.cand == nil {
			return p, nil
		}
		p = wider
	}
}
