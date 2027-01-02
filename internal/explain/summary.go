package explain

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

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
	Stopped  bool    // the node may not have returned all its rows, analyze only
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

// repeats returns how many times one run of n runs its child c, whose cost is that of one run. EXPLAIN does not give the
// rows that a filter reads: a subquery in it gets no limit here.
func repeats(n, c *hypo.Node) float64 {
	switch c.ParentRelationship {
	case "Inner":
		// Only a nested loop runs its inner side again, and a Materialize keeps the rows of its first run.
		if i := slices.IndexFunc(n.Plans, func(o *hypo.Node) bool { return o.ParentRelationship == "Outer" }); i >= 0 &&
			n.NodeType == "Nested Loop" && c.NodeType != "Materialize" {
			return n.Plans[i].PlanRows
		}
	case "SubPlan":
		// One that runs once and keeps its rows is written "(hashed SubPlan 1)".
		call := "(" + c.SubplanName + ")"
		if strings.Contains(n.Filter+n.JoinFilter, call) {
			return math.Inf(1)
		}
		if strings.Contains(strings.Join(n.Output, " "), call) {
			return n.PlanRows
		}
	}
	return 1
}

// stopped reports whether c, a child of n, may have ended before it returned all its rows, as below a LIMIT. above is the
// same for n.
func stopped(n, c *hypo.Node, above bool) bool {
	switch n.NodeType {
	case "Sort", "Hash", "Bitmap Heap Scan": // they read all of it first
		above = false
	case "Aggregate":
		above = above && n.Strategy == "Sorted"
	case "Limit":
		above = above || n.ActualRows >= n.PlanRows // with fewer rows than its count, it has read them all
	case "Nested Loop":
		above = above || c.ParentRelationship == "Inner" && (n.JoinType == "Semi" || n.JoinType == "Anti")
	}
	// EXISTS reads one row. It is the only subquery whose plan returns no column.
	return above || len(c.Output) == 0 && (c.ParentRelationship == "SubPlan" || c.ParentRelationship == "InitPlan")
}

// flatten lists the nodes in plan order, with their self cost, or self time, as Share. runs is how many times n runs,
// always 1 with analyze, whose time counts every run. processes is the count of workers plus the leader of the nearest
// Gather ancestor, 1 when there is none. cut is what stopped says of n.
func flatten(n *hypo.Node, runs, processes float64, analyze, cut bool) []shown {
	self := measure(n, analyze) * runs
	rows := n.PlanRows
	if n.ParallelAware {
		rows *= processes
	}
	if n.WorkersPlanned > 0 {
		processes = float64(n.WorkersPlanned + 1)
	}
	var below []shown
	for _, c := range n.Plans {
		cost, again := measure(c, analyze)*runs, 1.0
		if !analyze && cost > 0 {
			// A later run can cost less than the first: never charge more than the cost that n has left.
			again = max(min(repeats(n, c), self/cost), 1)
		}
		self -= cost * again
		below = append(below, flatten(c, runs*again, processes, analyze, stopped(n, c, cut))...)
	}
	return append([]shown{{Node: n, Rows: rows, Actual: n.ActualRows * n.Loops, Stopped: analyze && cut, Share: max(self, 0)}}, below...)
}

// weigh selects the nodes that carry at least 10 % of the cost (or time), at most 5, largest first; the largest
// alone when none reaches 10 %.
func weigh(root *hypo.Node, analyze bool) []shown {
	nodes := flatten(root, 1, 1, analyze, false)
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
		rows, actual, each := s.Rows, s.Actual, ""
		if n.Loops > 1 && !n.ParallelAware { // every loop reads the whole table; those of a parallel scan share one read
			rows, actual, each = n.PlanRows, n.ActualRows, " per loop"
		}
		switch {
		case s.Stopped: // the rows it has returned do not tell how many match
			rows = max(rows, actual)
		case analyze:
			rows = actual
		}
		if t := tuples[table(n)]; isFilteredSeqScan(n) && t >= seqScanRows && rows <= t*seqScanFrac {
			warn("sequential scan of ~%s rows returns ~%s%s; an index on the filtered columns may help", approx(t), approx(rows), each)
		}
		// Plan Rows and Actual Rows are both per loop: compare them as is, not the loop total of Actual.
		hi, lo := max(n.PlanRows, n.ActualRows), min(n.PlanRows, n.ActualRows)
		if analyze && hi >= badEstimateMin && hi >= badEstimateX*lo && !(s.Stopped && hi == n.PlanRows) {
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
	nodes := flatten(p.Root, 1, 1, false, false)
	for _, name := range p.Indexes {
		if slices.ContainsFunc(nodes, func(s shown) bool { return s.Node.Index == name }) {
			used = append(used, name)
		}
	}
	return used
}
