package stats

import (
	"strings"
	"testing"
	"time"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/format"
	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testmcp"
)

func TestInvalidArguments(t *testing.T) {
	c := testmcp.New(t, Register, testmcp.NoDB)
	for args, want := range map[string]string{
		`{"sort_by":"cpu"}`: `ERROR: invalid sort_by "cpu": use resources, total_time or mean_time`,
		`{"sort_by":""}`:    `ERROR: invalid sort_by "": use resources, total_time or mean_time`,
		`{"limit":0}`:       "ERROR: invalid limit 0: must be between 1 and 100",
		`{"limit":101}`:     "ERROR: invalid limit 101: must be between 1 and 100",
	} {
		test.Equal(t, c.Fails(t, "get_top_queries", args), want)
	}
	// The defaults are valid: only the missing server stops the call.
	test.Contains(t, c.Fails(t, "get_top_queries", nil), "ERROR: cannot connect to the database: ")
}

// A name cannot forge a line of the prefix. The query is cut at 500 characters whatever --max-cell, which holds for the
// other cells.
func TestRender(t *testing.T) {
	res := topQueries{
		SortBy: "total_time", Database: "d\n-- forged", User: "a\n-- forged", Since: "unknown", Elapsed: 4 * time.Millisecond,
		Table: format.Table{Columns: []string{"calls", "wal_pct", "query"}, More: true, Rows: [][]format.Cell{
			{format.Cell(strings.Repeat("9", 50)), nil, format.Cell(strings.Repeat("a", 600))},
			{format.Cell("1"), format.Cell("0.1"), format.Cell(db.MaskedText)},
		}},
	}
	got, err := renderTopQueries(res, testmcp.Config(t, "--max-cell=16", testmcp.NoDB))
	test.NoErr(t, err)
	test.Equal(t, got, `-- by total_time, database d\n-- forged, statistics since unknown
-- 1 of 2 query texts hidden: grant pg_read_all_stats to a\n-- forged to read them
calls,wal_pct,query
`+strings.Repeat("9", 16)+`…[+34 chars],\N,`+strings.Repeat("a", 500)+`…[+100 chars]
1,0.1,<insufficient privilege>
-- 2 rows, truncated (more than 2), 2 cells shortened, 4 ms
-- Change limit (at most 100) or sort_by to see other queries.
`)
}
