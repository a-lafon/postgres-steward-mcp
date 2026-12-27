package explain

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/format"
	"github.com/a-lafon/postgres-steward-mcp/internal/hypo"
)

const (
	maxNodes       = 5
	minShare       = 0.10
	seqScanRows    = 10000 // minimum reltuples for the sequential scan warning
	seqScanFrac    = 0.01
	badEstimateMin = 100
	badEstimateX   = 10
)

// shown is a plan node selected for the summary.
type shown struct {
	Node     *hypo.Node
	Share    float64 // fraction of the summed self cost (or self time)
	Rows     float64 // estimated rows, all processes
	Actual   float64 // actual rows times loops, analyze only
	Warnings []string
}

// summary is the computed result of explain_query.
type summary struct {
	Before  *hypo.Plan // the plan without the hypothetical indexes, nil when there are none
	Plan    *hypo.Plan
	Analyze bool
	Generic bool
	Nodes   []shown
}

// measure is the node's total cost, or its total time over all loops with analyze.
func measure(n *hypo.Node, analyze bool) float64 {
	if analyze {
		return n.ActualTotalMs * n.Loops
	}
	return n.TotalCost
}

// flatten lists the nodes in plan order, with their self cost, or self time, as Share. processes is the count of
// workers plus the leader of the nearest Gather ancestor, 1 when there is none.
func flatten(n *hypo.Node, processes float64, analyze bool) []shown {
	self := measure(n, analyze)
	rows := n.PlanRows
	if n.ParallelAware {
		rows *= processes
	}
	if n.WorkersPlanned > 0 {
		processes = float64(n.WorkersPlanned + 1)
	}
	var below []shown
	for _, c := range n.Plans {
		self -= measure(c, analyze)
		below = append(below, flatten(c, processes, analyze)...)
	}
	return append([]shown{{Node: n, Rows: rows, Actual: n.ActualRows * n.Loops, Share: max(self, 0)}}, below...)
}

// weigh selects the nodes that carry at least 10 % of the cost (or time), at most 5, largest first; the largest
// alone when none reaches 10 %.
func weigh(root *hypo.Node, analyze bool) []shown {
	nodes := flatten(root, 1, analyze)
	var sum float64
	for _, s := range nodes {
		sum += s.Share
	}
	if sum > 0 {
		for i := range nodes {
			nodes[i].Share /= sum
		}
	}
	slices.SortStableFunc(nodes, func(a, b shown) int { return cmp.Compare(b.Share, a.Share) })
	n := 1
	for n < min(len(nodes), maxNodes) && nodes[n].Share >= minShare {
		n++
	}
	return nodes[:n]
}

// table is the schema-qualified relation of the node.
func table(n *hypo.Node) string { return n.Schema + "." + n.Relation }

func isFilteredSeqScan(n *hypo.Node) bool { return n.NodeType == "Seq Scan" && n.Filter != "" }

// reltuples reads, with one query, pg_class.reltuples of the tables that the shown sequential scans filter.
func reltuples(ctx context.Context, tx pgx.Tx, nodes []shown) (map[string]float64, error) {
	var schemas, names []string
	for _, s := range nodes {
		if isFilteredSeqScan(s.Node) {
			schemas, names = append(schemas, s.Node.Schema), append(names, s.Node.Relation)
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT n.nspname, c.relname, c.reltuples
FROM unnest($1::text[], $2::text[]) AS r(s, t)
JOIN pg_namespace n ON n.nspname = r.s
JOIN pg_class c ON c.relnamespace = n.oid AND c.relname = r.t`, schemas, names)
	if err != nil {
		return nil, fmt.Errorf("read relation sizes: %w", err)
	}
	var schema, name string
	var tuples float32
	out := map[string]float64{}
	_, err = pgx.ForEachRow(rows, []any{&schema, &name, &tuples}, func() error {
		out[schema+"."+name] = float64(tuples)
		return nil
	})
	return out, err
}

// addWarnings attaches the three warnings of the spec to the shown nodes.
func addWarnings(nodes []shown, analyze bool, tuples map[string]float64) {
	for i := range nodes {
		s := &nodes[i]
		n := s.Node
		warn := func(text string, args ...any) { s.Warnings = append(s.Warnings, fmt.Sprintf(text, args...)) }
		rows := s.Rows
		if analyze {
			rows = s.Actual
		}
		if t := tuples[table(n)]; isFilteredSeqScan(n) && t >= seqScanRows && rows <= t*seqScanFrac {
			warn("sequential scan of ~%s rows returns ~%s; an index on the filtered columns may help", approx(t), approx(rows))
		}
		// Plan Rows and Actual Rows are both per loop: compare them as is, not the loop total of Actual.
		hi, lo := max(n.PlanRows, n.ActualRows), min(n.PlanRows, n.ActualRows)
		if analyze && hi >= badEstimateMin && hi >= badEstimateX*lo {
			per, hint := "", ""
			if n.Loops > 1 {
				per = " per loop"
			}
			if n.Relation != "" {
				hint = " (ANALYZE " + table(n) + ")"
			}
			warn("row estimate off by %.0fx (estimated %s, actual %s%s); statistics may be stale%s",
				hi/max(lo, 1), approx(n.PlanRows), approx(n.ActualRows), per, hint)
		}
		if n.SortSpaceType == "Disk" {
			warn("sort spilled to disk (%s); raise work_mem or add an index that provides the order", format.Size(int64(n.SortSpaceUsedKB*1024)))
		}
	}
}

func approx(f float64) string { return format.Approx(int64(math.Round(f))) }

// usedIndexes returns the names of the hypothetical indexes that the plan scans, in creation order.
func usedIndexes(p *hypo.Plan) (used []string) {
	nodes := flatten(p.Root, 1, false)
	for _, name := range p.Indexes {
		if slices.ContainsFunc(nodes, func(s shown) bool { return s.Node.Index == name }) {
			used = append(used, name)
		}
	}
	return used
}
