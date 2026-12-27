package indexadv

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/a-lafon/postgres-steward-mcp/internal/format"
	"github.com/a-lafon/postgres-steward-mcp/internal/safesql"
)

const (
	maxQueryLines = 10  // workload query lines shown
	queryCap      = 120 // code points of a query text
	reasonCap     = 200 // code points of a skip reason
)

// render writes the answer as text of at most maxBytes bytes. When it does not fit, it drops the unserved-query
// lines, then the workload query lines, then the last table rows, and as a last resort cuts the text.
func render(res result, maxBytes int) string {
	var s string
	for rows := len(res.Picks); rows >= 0; rows-- {
		for _, with := range []struct{ hints, queries bool }{{true, true}, {false, true}, {false, false}} {
			if s = compose(res, with.hints, with.queries, rows); len(s) <= maxBytes {
				return s
			}
		}
	}
	s = s[:maxBytes]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// compose builds the text with the first rows of the table, the unserved-query lines when withHints is set and the
// workload query lines when withQueries is set.
func compose(res result, withHints, withQueries bool, rows int) string {
	var b strings.Builder
	switch {
	case len(res.Queries) == 0:
		b.WriteString("No index recommendation: no query could be analyzed.\n")
	case res.NoColumns:
		b.WriteString("No index recommendation: the queries have no column in WHERE, JOIN, HAVING or ORDER BY that an index could serve.\n")
	case len(res.Picks) == 0:
		reason := "no candidate lowers the workload cost by at least 10%"
		if res.Partial { // the budget cut the first round: "no gain" is unproven
			reason = "the time budget ended the search before every candidate was evaluated"
		}
		fmt.Fprintf(&b, "No index recommendation: %s.\nWorkload cost %s (%s, %s evaluated), %s\n", reason, cost(res.Base),
			format.Count(len(res.Queries), "query", "queries"), format.Count(res.Candidates, "candidate", "candidates"), format.Duration(res.Elapsed))
	default:
		_, size := indexes(res.Picks)
		fmt.Fprintf(&b, "Workload cost %s → %s (%s), %s, +%s, %s\n", cost(res.Base), cost(res.Final), change(res.Base, res.Final),
			format.Count(len(res.Picks), "index", "indexes"), format.Size(size), format.Duration(res.Elapsed))
		b.WriteString(format.CSVLine("#", "cost_change", "size", "ddl"))
		prev := res.Base
		for i, p := range res.Picks[:rows] {
			b.WriteString(format.CSVLine(strconv.Itoa(i+1), change(res.Base, res.Base+p.cost-prev), format.Size(p.size), p.cand.ddl()))
			prev = p.cost
		}
		changes := make([]string, len(res.Queries))
		for i, q := range res.Queries {
			c := change(q.base, q.final)
			if c == "+0.0%" {
				c = "0.0% (unchanged)"
			}
			changes[i] = fmt.Sprintf("Q%d %s", q.n, c)
		}
		fmt.Fprintf(&b, "Per query: %s\n", strings.Join(changes, ", "))
		if withHints {
			for _, u := range res.Unserved {
				b.WriteString(unservedLine(u))
			}
		}
		if res.BelowShare && len(res.Unserved) == 0 {
			b.WriteString("Not recommended: other indexes would each lower the workload cost by less than 1%.\n")
		}
	}
	if withQueries && res.Workload {
		for _, q := range res.Queries[:min(maxQueryLines, len(res.Queries))] {
			fmt.Fprintf(&b, "Q%d (calls %d, mean %s): %s\n", q.n, q.Calls, format.Duration(time.Duration(q.MeanMs*float64(time.Millisecond))),
				format.Shorten(safesql.EraseLiterals(q.SQL), queryCap))
		}
	}
	var skipped []string
	for _, q := range res.All {
		if q.skipped == nil {
			continue
		}
		reason := q.skipped.Error()
		if pe, ok := errors.AsType[*pgconn.PgError](q.skipped); ok {
			reason = pe.Message
		}
		skipped = append(skipped, fmt.Sprintf("Q%d (%s)", q.n, format.OneLine(format.Shorten(reason, reasonCap))))
	}
	if skipped != nil {
		fmt.Fprintf(&b, "Skipped: %s\n", strings.Join(skipped, "; "))
	}
	if res.Hidden > 0 {
		fmt.Fprintf(&b, "%s hidden: grant pg_read_all_stats to %s to analyze them\n",
			format.Count(res.Hidden, "query text", "query texts"), format.Field(res.Role))
	}
	if res.Partial {
		b.WriteString("Stopped at the 30 s time budget: recommendations may be incomplete.\n")
	}
	return b.String()
}

// unservedLine renders an index left out of the selection that serves queries the picks leave unserved: their own
// cost change, then the workload cost change and the size.
func unservedLine(u unserved) string {
	s := "Not recommended, small workload share: " + u.cand.ddl() + " "
	for i, q := range u.qs {
		s += fmt.Sprintf("Q%d %s, ", q.n, change(q.base, u.qcost[i]))
	}
	return s + "workload " + format.PercentChange(u.change) + ", " + format.Size(u.size) + "\n"
}

// cost renders a workload cost with one decimal, and as a rounded count (38B, 604M) from a million up, where
// the weighted costs of a pg_stat_statements workload would otherwise run to a dozen digits.
func cost(v float64) string {
	if v < 1e6 {
		return fmt.Sprintf("%.1f", v)
	}
	return format.Approx(int64(math.Round(v)))
}

// change renders the relative variation from base to now, 0 when there was no cost.
func change(base, now float64) string {
	if base == 0 {
		return format.PercentChange(0)
	}
	return format.PercentChange(now/base - 1)
}
