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

// args is the decoded input of both tools; Queries is absent from the workload tool's schema.
type args struct {
	Queries        []string `json:"queries"`
	MaxIndexSizeMB *int     `json:"max_index_size_mb"`
	Method         *string  `json:"method"`
}

// workloadArgs is the input of analyze_workload_indexes: it refuses `queries` as an unknown argument.
type workloadArgs struct {
	MaxIndexSizeMB *int    `json:"max_index_size_mb"`
	Method         *string `json:"method"`
}

// Register adds analyze_query_indexes and analyze_workload_indexes to r.
func Register(r *server.Registry) {
	cfg := r.Config()
	a := &advisor{cfg: cfg, policy: r.Policy(), db: r.DB()}
	r.Add(server.Tool{
		Group:       "index",
		Name:        "analyze_query_indexes",
		Title:       "Index advice for queries",
		Description: queryToolDescription,
		Schema:      querySchema,
		Handler: server.Handle(func(ctx context.Context, in args) (string, error) {
			if err := checkQueries(in.Queries); err != nil {
				return "", err
			}
			maxMB, err := validate(in.MaxIndexSizeMB, in.Method)
			if err != nil {
				return "", err
			}
			return a.run(ctx, request{queries: in.Queries, maxBytes: maxMB * mebibyte})
		}),
	})
	r.Add(server.Tool{
		Group:       "index",
		Name:        "analyze_workload_indexes",
		Title:       "Index advice for workload",
		Description: workloadToolDescription,
		Schema:      workloadSchema,
		Handler: server.Handle(func(ctx context.Context, in workloadArgs) (string, error) {
			maxMB, err := validate(in.MaxIndexSizeMB, in.Method)
			if err != nil {
				return "", err
			}
			return a.run(ctx, request{workload: true, maxBytes: maxMB * mebibyte})
		}),
	})
}

// checkQueries applies the size rules of the queries list.
func checkQueries(qs []string) error {
	switch {
	case len(qs) == 0:
		return errors.New("Please provide a non-empty list of queries to analyze.") //nolint:staticcheck // text fixed by the spec (crystaldba's)
	case len(qs) > maxQueries:
		return errors.New("Please provide a list of up to 10 queries to analyze.") //nolint:staticcheck // text fixed by the spec (crystaldba's)
	}
	return nil
}

// validate applies the parameter rules shared by both tools and returns max_index_size_mb.
func validate(maxMB *int, method *string) (int64, error) {
	if method != nil {
		switch *method {
		case "dta":
		case "llm":
			return 0, errors.New(`method "llm" is not supported by postgres-steward-mcp; use "dta"`)
		default:
			return 0, fmt.Errorf("invalid method %q: use dta", *method)
		}
	}
	mb := defaultMaxMB
	if maxMB != nil {
		mb = *maxMB
	}
	if mb < 1 {
		return 0, errors.New("max_index_size_mb must be at least 1")
	}
	// Callers multiply by mebibyte: a larger value would overflow int64.
	if int64(mb) > math.MaxInt64/mebibyte {
		return 0, fmt.Errorf("max_index_size_mb must be at most %d", int64(math.MaxInt64/mebibyte))
	}
	return int64(mb), nil
}
