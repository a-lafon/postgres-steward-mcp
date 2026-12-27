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
	SQL     string       `json:"sql"`
	Analyze bool         `json:"analyze"`
	Verbose bool         `json:"verbose"`
	Hypo    []hypo.Index `json:"hypothetical_indexes"`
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

// validate applies the checks of the spec in order and returns the function calls the gate still has to settle.
// Only the hypothetical indexes need the server, once they are valid, so a bad argument costs no round trip.
func validate(ctx context.Context, cfg *config.Config, policy *safesql.Policy, d *db.DB, in args) ([]safesql.FuncRef, error) {
	if len(in.Hypo) > 0 {
		if in.Analyze {
			return nil, errors.New("analyze cannot be combined with hypothetical indexes")
		}
		if err := hypo.Validate(in.Hypo); err != nil {
			return nil, err
		}
		info, err := d.Info(ctx)
		if err != nil {
			return nil, err
		}
		if err := hypo.Require(info, "hypothetical indexes need"); err != nil {
			return nil, err
		}
	}
	count, kind, err := safesql.Classify(in.SQL)
	switch {
	case err != nil:
		return nil, err // already starts with "syntax error:"
	case count != 1:
		return nil, errors.New("explain_query takes exactly one statement")
	case kind == safesql.Explain:
		return nil, errors.New("pass the query without EXPLAIN; use the analyze and verbose parameters instead")
	case in.Analyze && kind != safesql.Select:
		return nil, errors.New("analyze is only allowed on SELECT, VALUES, TABLE or WITH … SELECT queries")
	}
	var refs []safesql.FuncRef
	if cfg.AccessMode == config.Restricted {
		st, err := safesql.Check(in.SQL, policy)
		if err != nil {
			return nil, unrestrictedHint(in, err)
		}
		if st.Kind != safesql.Select {
			return nil, errors.New("restricted mode: only SELECT, VALUES, TABLE or WITH … SELECT queries can be explained")
		}
		refs = st.Unresolved
	}
	if in.Analyze && safesql.HasParams(in.SQL) {
		return nil, errors.New("analyze is not possible with $n parameters; replace them with values")
	}
	return refs, nil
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
	refs, err := validate(ctx, cfg, policy, d, in)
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
		out, err = explainTx(ctx, tx, cfg.MaxBytes, in)
		return err
	})
	if err != nil {
		return "", err
	}
	return out + "\n" + format.RenderTag("plan", time.Since(start)), nil
}

func explainTx(ctx context.Context, tx pgx.Tx, maxBytes int, in args) (string, error) {
	var before, plan *hypo.Plan
	var err error
	if len(in.Hypo) > 0 {
		if before, err = hypo.Explain(ctx, tx, in.SQL, nil, false); err != nil {
			return "", err
		}
	}
	// Without hypothetical indexes the verbose form needs no JSON plan: skip it, or ANALYZE runs the query twice.
	if before != nil || !in.Verbose {
		if plan, err = hypo.Explain(ctx, tx, in.SQL, in.Hypo, in.Analyze); err != nil {
			return "", err
		}
	}
	if in.Verbose {
		text, err := hypo.ExplainText(ctx, tx, in.SQL, in.Hypo, in.Analyze)
		if err != nil {
			return "", err
		}
		return renderVerbose(text, before, plan, maxBytes), nil
	}
	nodes := weigh(plan.Root, in.Analyze)
	tuples, err := reltuples(ctx, tx, nodes)
	if err != nil {
		return "", err
	}
	addWarnings(nodes, in.Analyze, tuples)
	return renderSummary(summary{Before: before, Plan: plan, Analyze: in.Analyze, Generic: safesql.HasParams(in.SQL), Nodes: nodes}, maxBytes), nil
}
