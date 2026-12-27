// Package explain implements the explain_query tool: a compact summary of a query plan, optionally with
// hypothetical indexes, always run in a read-only transaction that is rolled back.
package explain

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/config"
	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/format"
	"github.com/a-lafon/postgres-steward-mcp/internal/hypo"
	"github.com/a-lafon/postgres-steward-mcp/internal/safesql"
	"github.com/a-lafon/postgres-steward-mcp/internal/server"
)

const (
	toolDescription = "Explains the execution plan for a SQL query, showing how the database will execute it and provides detailed cost estimates. " +
		"Queries with $n parameters get a generic plan. The result summarizes the costliest nodes; verbose returns the full plan. " +
		"For index recommendations, use analyze_query_indexes."
)

// footerReserve leaves room in the byte budget for the "-- plan, <duration>" footer line.
const footerReserve = 40

const inputSchema = `{"properties":{` +
	`"analyze":{"default":false,"description":"Runs the query, in a read-only transaction that is rolled back, and reports its real statistics instead of estimates. Slower.","type":"boolean"},` +
	`"hypothetical_indexes":{"default":[],"description":"Indexes to simulate without creating them, e.g. ` +
	`[{\"table\":\"orders\",\"columns\":[\"user_id\",\"created_at\"]}]. using is the index method, btree by default.",` +
	`"items":{"additionalProperties":false,"properties":{"columns":{"items":{"type":"string"},"minItems":1,"type":"array"},` +
	`"table":{"type":"string"},"using":{"type":"string"}},"required":["table","columns"],"type":"object"},"type":"array"},` +
	`"sql":{"description":"SQL query to explain","type":"string"},` +
	`"verbose":{"default":false,"description":"When true, returns the full PostgreSQL text plan instead of the summary.","type":"boolean"}},` +
	`"required":["sql"],"type":"object"}`

// args is the decoded input of explain_query.
type args struct {
	SQL     string `json:"sql"`
	Analyze bool   `json:"analyze"`
	Verbose bool   `json:"verbose"`
	Hypo    []struct {
		Table   string   `json:"table"`
		Columns []string `json:"columns"`
		Using   string   `json:"using"`
	} `json:"hypothetical_indexes"`
}

// Register adds explain_query to r.
func Register(r *server.Registry) {
	cfg, policy := r.Config(), r.Policy()
	r.Add(server.Tool{
		Group:       "explain",
		Name:        "explain_query",
		Title:       "Explain query",
		Description: toolDescription,
		Schema:      inputSchema,
		Handler: server.Handle(func(ctx context.Context, in args) (string, error) {
			return explain(ctx, cfg, policy, r.DB(), in)
		}),
	})
}

// validate applies the checks of the spec in order and returns the hypothetical indexes, plus the function
// calls the gate still has to settle.
// info is called only when a check needs the server (hypothetical indexes), so a bad argument costs no round trip.
func validate(cfg *config.Config, policy *safesql.Policy, info func() (db.Info, error), in args) ([]hypo.Index, []safesql.FuncRef, error) {
	var idxs []hypo.Index
	if in.Analyze && len(in.Hypo) > 0 {
		return nil, nil, errors.New("analyze cannot be combined with hypothetical indexes")
	}
	for _, h := range in.Hypo {
		idx := hypo.Index{Table: h.Table, Columns: h.Columns, Using: h.Using}
		if err := hypo.Validate(idx); err != nil {
			return nil, nil, err
		}
		idxs = append(idxs, idx)
	}
	if len(idxs) > 0 {
		inf, err := info()
		if err != nil {
			return nil, nil, err
		}
		if !hypo.Available(inf) {
			return nil, nil, fmt.Errorf("hypothetical indexes need the hypopg extension: run CREATE EXTENSION hypopg (the server needs the postgresql-%d-hypopg package)", inf.VersionNum/10000)
		}
	}
	count, kind, err := safesql.Classify(in.SQL)
	switch {
	case err != nil:
		return nil, nil, err // already starts with "syntax error:"
	case count != 1:
		return nil, nil, errors.New("explain_query takes exactly one statement")
	case kind == safesql.Explain:
		return nil, nil, errors.New("pass the query without EXPLAIN; use the analyze and verbose parameters instead")
	case in.Analyze && kind != safesql.Select:
		return nil, nil, errors.New("analyze is only allowed on SELECT, VALUES, TABLE or WITH … SELECT queries")
	}
	var refs []safesql.FuncRef
	if cfg.AccessMode == config.Restricted {
		st, err := safesql.Check(in.SQL, policy)
		if err != nil {
			return nil, nil, unrestrictedHint(in, err)
		}
		if st.Kind != safesql.Select {
			return nil, nil, errors.New("restricted mode: only SELECT, VALUES, TABLE or WITH … SELECT queries can be explained")
		}
		refs = st.Unresolved
	}
	if in.Analyze && safesql.HasParams(in.SQL) {
		return nil, nil, errors.New("analyze is not possible with $n parameters; replace them with values")
	}
	return idxs, refs, nil
}

// unrestrictedHint names the flag when unrestricted mode would have explained the refused statement: EXPLAIN
// takes it, and a plain EXPLAIN plans it in the read-only transaction. A denied function and a read of other
// sessions' query texts are the exceptions, as in execute_sql: naming the flag would advise undoing the protection.
func unrestrictedHint(in args, err error) error {
	var denied *safesql.DeniedFuncError
	var activity *safesql.ActivityError
	if in.Analyze || errors.As(err, &denied) || errors.As(err, &activity) {
		return err
	}
	if _, _, pErr := safesql.Classify("EXPLAIN " + in.SQL); pErr != nil {
		return err
	}
	return fmt.Errorf("%w; start the server with --access-mode=unrestricted to explain it", err)
}

func explain(ctx context.Context, cfg *config.Config, policy *safesql.Policy, d *db.DB, in args) (string, error) {
	// A query copied from get_top_queries has `interval $1`: fix it before every check and the EXPLAIN.
	in.SQL = safesql.RewriteTypedParams(in.SQL)
	idxs, refs, err := validate(cfg, policy, func() (db.Info, error) { return d.Info(ctx) }, in)
	if err != nil {
		return "", err
	}
	start := time.Now()
	var out string
	err = d.ReadOnly(ctx, func(ctx context.Context, tx pgx.Tx) error {
		// Only analyze runs the query; a plain EXPLAIN plans it, and the planner never folds a volatile function.
		if err := safesql.Gate(ctx, tx, refs, in.Analyze); err != nil {
			return err
		}
		var err error
		out, err = explainTx(ctx, tx, cfg.MaxBytes, in, idxs)
		return err
	})
	if err != nil {
		return "", err
	}
	return out + "\n" + format.RenderTag("plan", time.Since(start)), nil
}

func explainTx(ctx context.Context, tx pgx.Tx, maxBytes int, in args, idxs []hypo.Index) (string, error) {
	s := summary{Analyze: in.Analyze, Generic: safesql.HasParams(in.SQL)}
	// Without hypothetical indexes the verbose form needs no JSON plan: skip it, or ANALYZE runs the query twice.
	if in.Verbose && len(idxs) == 0 {
		text, err := hypo.ExplainText(ctx, tx, in.SQL, nil, in.Analyze)
		if err != nil {
			return "", err
		}
		return renderVerbose(text, nil, maxBytes), nil
	}
	var before *hypo.Node
	if len(idxs) > 0 {
		var err error
		if before, _, err = hypo.ExplainWithTotals(ctx, tx, in.SQL, nil, false); err != nil {
			return "", err
		}
	}
	root, tot, err := hypo.ExplainWithTotals(ctx, tx, in.SQL, idxs, in.Analyze)
	if err != nil {
		return "", err
	}
	if before != nil {
		s.Hypo = &hypoSummary{Before: before.TotalCost, After: root.TotalCost, Used: usedIndexes(root, tot.HypoIndexNames)}
	}
	if in.Verbose {
		text, err := hypo.ExplainText(ctx, tx, in.SQL, idxs, in.Analyze)
		if err != nil {
			return "", err
		}
		return renderVerbose(text, s.Hypo, maxBytes), nil
	}
	s.TotalCost, s.Rows, s.ExecutionMs = root.TotalCost, root.PlanRows, tot.ExecutionMs
	if root.ActualRows != nil {
		a := *root.ActualRows * loops(root)
		s.ActualRows = &a
	}
	s.Nodes = weigh(root, in.Analyze)
	schemas, names := seqScanned(s.Nodes)
	tuples, err := reltuples(ctx, tx, schemas, names)
	if err != nil {
		return "", err
	}
	addWarnings(s.Nodes, in.Analyze, tuples)
	return renderSummary(s, maxBytes), nil
}
