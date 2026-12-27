// Package indexadv implements the index advisor tools, analyze_query_indexes and analyze_workload_indexes: a
// greedy search (crystaldba's DTA) over candidate btree indexes, priced with hypothetical indexes and the planner's
// cost estimates, in one read-only transaction.
package indexadv

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/a-lafon/postgres-steward-mcp/internal/server"
)

const (
	defaultMaxMB = 10000
	maxQueries   = 10
	mebibyte     = 1 << 20

	queryToolDescription = "Recommends indexes for up to 10 SELECT queries: candidate btree indexes are priced as hypothetical indexes " +
		"(hypopg) with the planner's estimates, and each recommendation comes with its CREATE INDEX, cost change and size. " +
		"For the queries the database runs most, use analyze_workload_indexes."
	workloadToolDescription = "Recommends indexes for the workload of the current database: the statements in pg_stat_statements run " +
		"at least 50 times with a mean of 5 ms or more, priced like analyze_query_indexes. Needs the pg_stat_statements and hypopg " +
		"extensions. For queries you choose, use analyze_query_indexes."
)

// The properties both tools take, then the schema of each.
const (
	sizeProperty   = `"max_index_size_mb":{"default":10000,"description":"Max index size in MB","type":"integer"}`
	methodProperty = `"method":{"default":"dta","description":"Analysis method: dta, the only one supported","enum":["dta"],"type":"string"}`

	querySchema = `{"properties":{` + sizeProperty + `,` + methodProperty +
		`,"queries":{"description":"List of Query strings to analyze","items":{"type":"string"},"type":"array"}},"required":["queries"],"type":"object"}`
	workloadSchema = `{"properties":{` + sizeProperty + `,` + methodProperty + `},"type":"object"}`
)

// workloadArgs is the input of analyze_workload_indexes: it refuses `queries` as an unknown argument.
type workloadArgs struct {
	MaxIndexSizeMB *int    `json:"max_index_size_mb"`
	Method         *string `json:"method"`
}

// args is the input of analyze_query_indexes.
type args struct {
	Queries []string `json:"queries"`
	workloadArgs
}

// Register adds analyze_query_indexes and analyze_workload_indexes to r.
func Register(r *server.Registry) {
	a := &advisor{cfg: r.Config(), policy: r.Policy(), db: r.DB()}
	r.Add(server.Tool{
		Group:       "index",
		Name:        "analyze_query_indexes",
		Title:       "Index advice for queries",
		Description: queryToolDescription,
		Schema:      querySchema,
		Handler: server.Handle(func(ctx context.Context, in args) (string, error) {
			switch n := len(in.Queries); {
			case n == 0:
				return "", errors.New("Please provide a non-empty list of queries to analyze.") //nolint:staticcheck // text fixed by the spec (crystaldba's)
			case n > maxQueries:
				return "", errors.New("Please provide a list of up to 10 queries to analyze.") //nolint:staticcheck // text fixed by the spec (crystaldba's)
			}
			return a.run(ctx, in.Queries, in.workloadArgs)
		}),
	})
	r.Add(server.Tool{
		Group:       "index",
		Name:        "analyze_workload_indexes",
		Title:       "Index advice for workload",
		Description: workloadToolDescription,
		Schema:      workloadSchema,
		Handler: server.Handle(func(ctx context.Context, in workloadArgs) (string, error) {
			return a.run(ctx, nil, in)
		}),
	})
}

// maxBytes checks the arguments that both tools take and returns the budget for the index sizes.
func (in workloadArgs) maxBytes() (int64, error) {
	if in.Method != nil && *in.Method != "dta" {
		if *in.Method == "llm" {
			return 0, errors.New(`method "llm" is not supported by postgres-steward-mcp; use "dta"`)
		}
		return 0, fmt.Errorf("invalid method %q: use dta", *in.Method)
	}
	mb := int64(defaultMaxMB)
	if in.MaxIndexSizeMB != nil {
		mb = int64(*in.MaxIndexSizeMB)
	}
	if mb < 1 {
		return 0, errors.New("max_index_size_mb must be at least 1")
	}
	if mb > math.MaxInt64/mebibyte { // its bytes would overflow
		return 0, fmt.Errorf("max_index_size_mb must be at most %d", int64(math.MaxInt64/mebibyte))
	}
	return mb * mebibyte, nil
}
