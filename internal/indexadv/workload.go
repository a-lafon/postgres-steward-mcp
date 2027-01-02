package indexadv

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/a-lafon/postgres-steward-mcp/internal/config"
	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/safesql"
)

//go:embed workload.sql
var workloadSQL string

// Workload thresholds of crystaldba 0.3.0. Variables, so that tests can lower them.
var (
	minCalls  int64   = 50
	minMeanMs float64 = 5
)

// query is one statement of the analyzed workload.
type query struct {
	SQL    string  // as given, never lowercased
	Weight float64 // 1, or total_exec_time for the workload tool
	Calls  int64   // workload tool only
	MeanMs float64 // workload tool only

	n           int // its position, from 1, which names it Q1, Q2, ...
	rels        []safesql.RelRef
	refs        []safesql.ColumnRef
	tables      []*table // of rels, nil for a relation that is not resolved
	exact       bool     // every relation is a resolved table, so its plan depends on the indexes of q.tables only
	cost        float64  // the planner's, without any hypothetical index
	base, final float64  // the weighted cost, before and after the picks
	skipped     error    // why it is left out of the analysis
}

// loadWorkload reads the frequent, slow statements of the current database, heaviest first. It leaves out, and counts,
// the ones whose text is masked, which no planner can read.
func loadWorkload(ctx context.Context, tx pgx.Tx) (qs []*query, masked int, err error) {
	rows, _ := tx.Query(ctx, workloadSQL, minCalls, minMeanMs) // CollectRows returns its error
	all, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*query, error) {
		q := &query{}
		return q, row.Scan(nil, &q.SQL, &q.Calls, &q.Weight, &q.MeanMs)
	})
	if err != nil {
		return nil, 0, db.StatementsError("read pg_stat_statements", err)
	}
	qs = slices.DeleteFunc(all, func(q *query) bool { return q.SQL == db.MaskedText })
	return qs, len(all) - len(qs), nil
}

// intake numbers the queries and returns the ones that are a single SELECT which the policy and the gate let through.
// The others get the reason why they are skipped.
func (a *advisor) intake(ctx context.Context, tx pgx.Tx, qs []*query) (kept []*query, err error) {
	for i, q := range qs {
		q.n = i + 1
		// pg_stat_statements writes a typed literal as `interval $1`: fix it before the check, so that the
		// checked text is the text that EXPLAIN runs.
		q.SQL = safesql.RewriteTypedParams(q.SQL)
		calls, err := a.check(q.SQL)
		if err == nil {
			// The tools only plan, so only a SECURITY DEFINER call is refused: planning evaluates STABLE and IMMUTABLE calls.
			err = safesql.Gate(ctx, tx, calls, false)
			// A failed catalog query aborts the transaction, so it ends the analysis.
			if _, failed := errors.AsType[*pgconn.PgError](err); failed || err != nil && ctx.Err() != nil {
				return nil, err
			}
		}
		if err == nil {
			q.refs, err = safesql.Refs(q.SQL)
		}
		if err != nil {
			q.skipped = err
			continue
		}
		if q.rels, err = safesql.Relations(q.SQL); err != nil {
			return nil, fmt.Errorf("read relations of Q%d: %w", q.n, err)
		}
		kept = append(kept, q)
	}
	return kept, nil
}

// check applies the safesql policy in restricted mode, and only the statement kind in unrestricted mode. It returns the
// function calls the gate still has to settle.
func (a *advisor) check(sql string) (calls []safesql.FuncRef, err error) {
	var st safesql.Statement
	count := 1 // or Check refuses the text
	if a.cfg.AccessMode == config.Restricted {
		st, err = safesql.Check(sql, a.policy)
	} else {
		count, st.Kind, err = safesql.Classify(sql)
	}
	if err == nil && (count != 1 || st.Kind != safesql.Select) {
		err = errors.New("not a single SELECT")
	}
	return st.Unresolved, err
}
