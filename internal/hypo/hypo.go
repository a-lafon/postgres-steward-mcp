// Package hypo creates hypothetical indexes with hypopg, explains queries with or without them and estimates
// their size. It always resets hypopg state before and after use, so nothing leaks to the next call.
package hypo

import (
	"fmt"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
)

// Index is a hypothetical index. Table may be schema-qualified; Using "" means btree. It is an alias, so that
// explain_query keeps the text of its errors on an argument of the wrong type.
type Index = struct {
	Table   string   `json:"table"`
	Columns []string `json:"columns"`
	Using   string   `json:"using"`
}

// Plan is the answer of EXPLAIN (FORMAT JSON).
type Plan struct {
	Root        *Node   `json:"Plan"`
	ExecutionMs float64 `json:"Execution Time"` // with ANALYZE
	// Indexes are the names hypopg gave to the created indexes, in input order.
	Indexes []string `json:"-"`
}

// Node is one node of a plan. ActualRows, ActualTotalMs, Loops and the sort space come with ANALYZE.
type Node struct {
	NodeType            string   `json:"Node Type"`
	ParentRelationship  string   `json:"Parent Relationship"`
	SubplanName         string   `json:"Subplan Name"`
	Output              []string `json:"Output"`
	Strategy            string   `json:"Strategy"`
	ParallelAware       bool     `json:"Parallel Aware"`
	ScanDirection       string   `json:"Scan Direction"`
	WorkersPlanned      int      `json:"Workers Planned"`
	Schema              string   `json:"Schema"`
	Relation            string   `json:"Relation Name"`
	Index               string   `json:"Index Name"`
	Filter              string   `json:"Filter"`
	IndexCond           string   `json:"Index Cond"`
	JoinType            string   `json:"Join Type"`
	HashCond            string   `json:"Hash Cond"`
	MergeCond           string   `json:"Merge Cond"`
	JoinFilter          string   `json:"Join Filter"`
	SortSpaceType       string   `json:"Sort Space Type"`
	TotalCost           float64  `json:"Total Cost"`
	PlanRows            float64  `json:"Plan Rows"`
	ActualRows          float64  `json:"Actual Rows"`
	ActualTotalMs       float64  `json:"Actual Total Time"`
	Loops               float64  `json:"Actual Loops"`
	RowsRemovedByFilter *float64 `json:"Rows Removed by Filter"`
	SortSpaceUsedKB     float64  `json:"Sort Space Used"`
	Plans               []*Node  `json:"Plans"`
}

// Require returns an error that says how to install hypopg when it is missing. what starts it, up to its verb.
func Require(info db.Info, what string) error {
	if _, ok := info.Extensions["hypopg"]; ok {
		return nil
	}
	return fmt.Errorf("%s the hypopg extension: run CREATE EXTENSION hypopg (the server needs the postgresql-%d-hypopg package)", what, info.VersionNum/10000)
}
