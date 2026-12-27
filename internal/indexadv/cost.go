package indexadv

import (
	"context"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/a-lafon/postgres-steward-mcp/internal/hypo"
)

// errBudget reports that the time budget ran out.
var errBudget = errors.New("time budget reached")

// costModel prices the workload under sets of hypothetical indexes with hypo.Explain. The cost of a query only
// depends on the indexes of its own tables, so costs are memoized on that restriction: adding an index to
// table T re-explains only the queries that reference T.
type costModel struct {
	tx       pgx.Tx
	queries  []*query
	deadline time.Time // past it, only the known answers are given
	costs    map[string]float64
	sizes    map[string]int64
}

// ask returns the answer to key: the known one, or the one that get reads. When the statement fails, the answer is
// failed, which keeps the candidate out of every selection.
func ask[T any](ctx context.Context, m *costModel, known map[string]T, key string, failed T, get func() (T, error)) (T, error) {
	v, ok := known[key]
	if ok {
		return v, nil
	}
	if time.Now().After(m.deadline) {
		return v, errBudget
	}
	v, err := get()
	if err != nil {
		if err := fatal(ctx, err); err != nil {
			return v, err
		}
		v = failed
	}
	known[key] = v
	return v, nil
}

// fatal returns the error that ends the analysis, or nil when err is about one query or one candidate only. A failed
// reset or an aborted transaction (25P02) is not: every later statement fails too.
func fatal(ctx context.Context, err error) error {
	pe, _ := errors.AsType[*pgconn.PgError](err)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, hypo.ErrReset) || pe != nil && pe.Code == "25P02":
		return err
	}
	return nil
}

// queryCost returns the planner's total cost of q under set, infinite when EXPLAIN fails.
func (m *costModel) queryCost(ctx context.Context, q *query, set []*candidate) (float64, error) {
	key := strconv.Itoa(q.n)
	var idxs []hypo.Index
	for _, c := range slices.SortedFunc(slices.Values(set), func(a, b *candidate) int { return strings.Compare(a.key, b.key) }) {
		if !q.exact || slices.Contains(q.tables, c.Table) {
			key += "|" + c.key
			idxs = append(idxs, c.index())
		}
	}
	if idxs == nil {
		return q.cost, nil
	}
	return ask(ctx, m, m.costs, key, math.Inf(1), func() (float64, error) {
		plan, err := hypo.Explain(ctx, m.tx, q.SQL, idxs, false)
		if err != nil {
			return 0, err
		}
		return plan.Root.TotalCost, nil
	})
}

// total returns Σ weight × cost of the workload under set, infinite when one EXPLAIN fails.
func (m *costModel) total(ctx context.Context, set []*candidate) (float64, error) {
	var sum float64
	for _, q := range m.queries {
		c, err := m.queryCost(ctx, q, set)
		if err != nil || math.IsInf(c, 1) {
			return c, err
		}
		sum += q.Weight * c
	}
	return sum, nil
}

// size returns the hypopg size estimate of c. An index that hypopg cannot create, such as one on a column type without
// btree support, is too large for any budget.
func (m *costModel) size(ctx context.Context, c *candidate) (int64, error) {
	return ask(ctx, m, m.sizes, c.key, math.MaxInt64, func() (int64, error) { return hypo.Size(ctx, m.tx, c.index()) })
}
