package stats

import (
	"fmt"

	"github.com/a-lafon/postgres-steward-mcp/internal/config"
	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/format"
)

// queryCap is the length at which a query text is shortened, whatever --max-cell says.
const queryCap = 500

func renderTopQueries(res topQueries, cfg *config.Config) (string, error) {
	res.Caps = make([]int, len(res.Columns))
	res.Caps[len(res.Caps)-1] = queryCap // the query text is the last column
	// Names go through Field so that a newline in one cannot forge a line of the prefix.
	res.Prefix = res.Replica + "-- by " + res.SortBy + ", database " + format.Field(res.Database) + ", statistics since " + res.Since
	hidden := 0
	for _, r := range res.Rows {
		if string(r[len(r)-1]) == db.MaskedText {
			hidden++
		}
	}
	// A role holding pg_read_all_stats never sees a masked text: a single one already means the privilege is missing.
	if hidden > 0 {
		count := "query texts"
		if hidden < len(res.Rows) {
			count = fmt.Sprintf("%d of %d query texts", hidden, len(res.Rows))
		}
		res.Prefix += "\n-- " + count + " hidden: grant pg_read_all_stats to " + format.Field(res.User) + " to read them"
	}
	res.Limit = len(res.Rows)
	res.Refine = fmt.Sprintf("-- Change limit (at most %d) or sort_by to see other queries.", maxLimit)
	return format.Render(res.Table, cfg.MaxBytes, cfg.MaxCell, res.Elapsed)
}
