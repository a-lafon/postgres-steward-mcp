// Package stats holds the tools that read server statistics, such as get_top_queries.
package stats

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/format"
	"github.com/a-lafon/postgres-steward-mcp/internal/safesql"
	"github.com/a-lafon/postgres-steward-mcp/internal/server"
)

//go:embed top_queries_time.sql
var timeSQL string

//go:embed top_queries_resources.sql
var resourcesSQL string

//go:embed top_queries_context.sql
var contextSQL string

//go:embed top_queries_context_legacy.sql
var contextLegacySQL string

// queries holds the statement of each sort_by. The ORDER BY column comes from here only.
var queries = map[string]string{
	"resources":  resourcesSQL,
	"total_time": strings.Replace(timeSQL, "{{order}}", "total_exec_time", 1),
	"mean_time":  strings.Replace(timeSQL, "{{order}}", "mean_exec_time", 1),
}

const maxLimit = 100

const inputSchema = `{"type":"object","properties":{` +
	`"sort_by":{"type":"string","enum":["resources","total_time","mean_time"],"default":"resources",` +
	`"description":"resources: statements over 5% of time, I/O or WAL, by total time. total_time: total execution time. mean_time: mean time per call."},` +
	`"limit":{"type":"integer","minimum":1,"maximum":100,"default":10,"description":"Number of queries to return"}}}`

// topQueries is the computed result of get_top_queries.
type topQueries struct {
	format.Table
	SortBy, Database, User, Since string
	Replica                       string // db.ReplicaNote
	Elapsed                       time.Duration
}

// input is the decoded input. An alias, so that a decoding error names the field without a Go type.
type input = struct {
	SortBy *string `json:"sort_by"`
	Limit  *int    `json:"limit"`
}

// Register adds get_top_queries to r.
func Register(r *server.Registry) {
	r.Add(server.Tool{
		Group:       "stats",
		Name:        "get_top_queries",
		Title:       "Top queries",
		Description: "Reports the slowest or most resource-intensive queries using data from the 'pg_stat_statements' extension. Only statements of the current database are reported.",
		Schema:      inputSchema,
		Handler: server.Handle(func(ctx context.Context, in input) (string, error) {
			res, err := getTopQueries(ctx, r.DB(), in)
			if err != nil {
				return "", err
			}
			return renderTopQueries(res, r.Config())
		}),
	})
}

// getTopQueries reads limit+1 rows to learn whether more exist.
func getTopQueries(ctx context.Context, d *db.DB, in input) (topQueries, error) {
	// Or compares the pointers, not the values: an explicit "" or 0 is refused below, not replaced by the default.
	sortBy, limit := *cmp.Or(in.SortBy, new("resources")), *cmp.Or(in.Limit, new(10))
	query, ok := queries[sortBy]
	if !ok {
		return topQueries{}, fmt.Errorf("invalid sort_by %q: use resources, total_time or mean_time", sortBy)
	}
	if limit < 1 || limit > maxLimit {
		return topQueries{}, fmt.Errorf("invalid limit %d: must be between 1 and %d", limit, maxLimit)
	}
	info, err := d.Info(ctx)
	if err != nil {
		return topQueries{}, err
	}
	// The queries read total_exec_time and wal_bytes, columns of extension 1.8.
	if err := info.RequireStatements("get_top_queries", 8); err != nil {
		return topQueries{}, err
	}
	// pg_stat_statements_info exists from extension 1.9; before, or for a version that cannot be read, the reset time
	// is reported as unknown.
	contextQuery := contextLegacySQL
	if db.AtLeast(info.Extensions["pg_stat_statements"], 1, 9) {
		contextQuery = contextSQL
	}
	res := topQueries{SortBy: sortBy}
	start := time.Now()
	err = d.ReadOnly(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, contextQuery).Scan(&res.Database, &res.User, &res.Since); err != nil {
			return err
		}
		if res.Replica, err = db.ReplicaNote(ctx, tx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, query, limit+1)
		if err != nil {
			return err
		}
		for _, f := range rows.FieldDescriptions() {
			res.Columns = append(res.Columns, f.Name)
		}
		res.Rows, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) ([]format.Cell, error) {
			raw := row.RawValues()
			cells := make([]format.Cell, len(raw))
			for i, v := range raw {
				cells[i] = bytes.Clone(v) // nil stays NULL
			}
			// The query text is the last column. Utility statements and comments reach it with their values.
			if q := cells[len(cells)-1]; q != nil {
				cells[len(cells)-1] = format.Cell(safesql.EraseLiterals(string(q)))
			}
			return cells, nil
		})
		return err
	})
	if err != nil {
		return topQueries{}, db.StatementsError("get top queries", err)
	}
	if len(res.Rows) > limit {
		res.Rows, res.More = res.Rows[:limit], true
	}
	res.Elapsed = time.Since(start)
	return res, nil
}
