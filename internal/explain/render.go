package explain

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/a-lafon/postgres-steward-mcp/internal/format"
	"github.com/a-lafon/postgres-steward-mcp/internal/hypo"
)

const maxExpr = 120

// renderSummary writes the summary, cut on whole lines to maxBytes.
func renderSummary(s summary, maxBytes int) string {
	root := s.Plan.Root
	head := fmt.Sprintf("Total cost %.2f, estimated rows %s", root.TotalCost, approx(root.PlanRows))
	if s.Analyze {
		head += ", actual rows " + approx(root.ActualRows*root.Loops) + ", execution " +
			format.Duration(time.Duration(s.Plan.ExecutionMs*float64(time.Millisecond)))
	}
	if s.Generic {
		head += ", generic plan ($n parameters)"
	}
	lines := append([]string{head}, hypoLines(s.Before, s.Plan)...)
	for _, n := range s.Nodes {
		lines = append(lines, nodeLine(n, s.Analyze))
		for _, w := range n.Warnings {
			lines = append(lines, "   WARNING: "+w)
		}
	}
	for i := range lines {
		lines[i] = format.OneLine(lines[i])
	}
	return format.Fit(lines, maxBytes, footerReserve)
}

// renderVerbose writes the TEXT plan, after the hypothetical comparison lines when there are indexes.
func renderVerbose(text string, before, after *hypo.Plan, maxBytes int) string {
	return format.Fit(append(hypoLines(before, after), strings.Split(text, "\n")...), maxBytes, footerReserve)
}

// hypoLines compares the plans without and with the hypothetical indexes; before is nil when there are none.
func hypoLines(before, after *hypo.Plan) []string {
	if before == nil {
		return nil
	}
	was, now := before.Root.TotalCost, after.Root.TotalCost
	change := 0.0
	if was > 0 {
		change = (now - was) / was
	}
	return []string{
		fmt.Sprintf("With hypothetical indexes: total cost %.2f -> %.2f (%s)", was, now, format.PercentChange(change)),
		"Hypothetical indexes used: " + cmp.Or(strings.Join(usedIndexes(after), ", "), "none (the planner did not choose them)"),
	}
}

// nodeName is the node type as Postgres's TEXT format names it.
func nodeName(n *hypo.Node) string {
	name := n.NodeType
	if n.ParallelAware {
		name = "Parallel " + name
	}
	if n.ScanDirection == "Backward" {
		name += " Backward"
	}
	return name
}

func nodeLine(s shown, analyze bool) string {
	n := s.Node
	var b strings.Builder
	b.WriteString("-> " + nodeName(n))
	if n.Index != "" {
		b.WriteString(" using " + n.Index)
	}
	if n.Relation != "" {
		b.WriteString(" on " + table(n))
	}
	if n.JoinType != "" {
		b.WriteString(" (" + n.JoinType + ")")
	}
	if analyze {
		fmt.Fprintf(&b, ": %s of time, rows %s (actual %s)", format.Percent(s.Share), approx(s.Rows), approx(s.Actual))
	} else {
		fmt.Fprintf(&b, ": %s of cost, rows %s", format.Percent(s.Share), approx(s.Rows))
	}
	if n.RowsRemovedByFilter != nil {
		b.WriteString(", removed by filter " + approx(*n.RowsRemovedByFilter*n.Loops)) // given per loop
	}
	for _, e := range []struct{ label, expr string }{
		{"filter", n.Filter}, {"index cond", n.IndexCond}, {"hash cond", n.HashCond},
		{"merge cond", n.MergeCond}, {"join filter", n.JoinFilter},
	} {
		if e.expr != "" {
			b.WriteString(", " + e.label + ": " + format.Shorten(e.expr, maxExpr))
		}
	}
	return b.String()
}
