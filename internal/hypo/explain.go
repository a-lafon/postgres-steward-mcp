package hypo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/format"
	"github.com/a-lafon/postgres-steward-mcp/internal/safesql"
)

const (
	preparedName = "steward_explain"
	// cleanupTimeout bounds the cleanup statements, which run even when the call's context is done.
	cleanupTimeout = 5 * time.Second
)

// ErrReset is wrapped by the error of a hypopg_reset() that fails, such as hypopg installed in a schema outside
// the search_path. It runs outside the savepoint, so the transaction is aborted: callers must not retry.
var ErrReset = errors.New("reset hypothetical indexes")

// Explain runs EXPLAIN (FORMAT JSON, VERBOSE) on query with the hypothetical indexes idxs created. It works inside a
// READ ONLY transaction. The caller refuses analyze with indexes, which only a plain EXPLAIN sees, and with $n
// parameters, which get a generic plan and no value.
func Explain(ctx context.Context, tx pgx.Tx, query string, idxs []Index, analyze bool) (*Plan, error) {
	out, names, err := run(ctx, tx, query, idxs, analyze, "JSON")
	if err != nil {
		return nil, err
	}
	return parsePlan(out, names)
}

// parsePlan decodes the one-element JSON array that EXPLAIN (FORMAT JSON) returns.
func parsePlan(out string, names []string) (*Plan, error) {
	var plans []Plan
	if err := json.Unmarshal([]byte(out), &plans); err != nil || len(plans) != 1 || plans[0].Root == nil {
		return nil, errors.New("unexpected EXPLAIN output")
	}
	plans[0].Indexes = names
	return &plans[0], nil
}

// ExplainText returns the Postgres TEXT plan of query, with the same options as Explain.
func ExplainText(ctx context.Context, tx pgx.Tx, query string, idxs []Index, analyze bool) (string, error) {
	out, _, err := run(ctx, tx, query, idxs, analyze, "TEXT")
	return out, err
}

// cleanup runs undo, which takes back what a call left in the session, and joins its failure, named what, to err. It
// ignores the cancellation of ctx: a canceled call still resets hypopg and deallocates on the connection that holds the
// state (behind a transaction pooler, the pool's release hook may reach another server connection).
func cleanup(ctx context.Context, err, what error, undo func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if failed := undo(ctx); failed != nil {
		return errors.Join(err, fmt.Errorf("%w: %w", what, failed))
	}
	return err
}

// session runs work in a savepoint, rolled back on error so that the transaction stays usable. When hypothetical is
// true, hypopg state is reset before and after, on success and on error.
func session(ctx context.Context, tx pgx.Tx, hypothetical bool, work func(tx pgx.Tx) error) (err error) {
	if hypothetical {
		reset := func(ctx context.Context) error {
			_, err := tx.Exec(ctx, "SELECT hypopg_reset()")
			return err
		}
		if err := reset(ctx); err != nil {
			return fmt.Errorf("%w: %w", ErrReset, err)
		}
		defer func() { err = cleanup(ctx, err, ErrReset, reset) }()
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		return fmt.Errorf("open savepoint: %w", err)
	}
	if err := work(sp); err != nil {
		return cleanup(ctx, err, errors.New("roll back savepoint"), sp.Rollback)
	}
	return sp.Commit(ctx)
}

// run executes the EXPLAIN and returns its raw output (one JSON document, or the TEXT lines) and the names of
// the hypothetical indexes it created.
func run(ctx context.Context, tx pgx.Tx, query string, idxs []Index, analyze bool, output string) (out string, names []string, err error) {
	explain := "EXPLAIN (FORMAT " + output + ", VERBOSE"
	if analyze {
		explain += ", ANALYZE, BUFFERS"
	}
	explain += ") "
	params, prepared := safesql.HasParams(query), false
	err = session(ctx, tx, len(idxs) > 0, func(tx pgx.Tx) error {
		for _, idx := range idxs {
			d, err := ddl(idx)
			if err != nil {
				return err
			}
			var name string
			if err := tx.QueryRow(ctx, "SELECT indexrelid, indexname FROM hypopg_create_index($1)", d).Scan(nil, &name); err != nil {
				return fmt.Errorf("create hypothetical index: %w", err)
			}
			names = append(names, name)
		}
		if params {
			prefix := "PREPARE " + preparedName + " AS "
			if _, err := tx.Exec(ctx, prefix+query); err != nil {
				return fmt.Errorf("prepare: %w", format.ShiftPosition(err, len(prefix)))
			}
			prepared = true
			if _, err := tx.Exec(ctx, "SET LOCAL plan_cache_mode = force_generic_plan"); err != nil {
				return fmt.Errorf("set plan_cache_mode: %w", err)
			}
			var n int
			if err := tx.QueryRow(ctx, "SELECT cardinality(parameter_types) FROM pg_prepared_statements WHERE name = $1", preparedName).Scan(&n); err != nil {
				return fmt.Errorf("read parameter count: %w", err)
			}
			query = "EXECUTE " + preparedName + "(" + strings.TrimSuffix(strings.Repeat("NULL, ", n), ", ") + ")"
		}
		rows, _ := tx.Query(ctx, explain+query) // CollectRows returns its error
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		out = strings.Join(lines, "\n")
		if params {
			return err
		}
		// The position of an error in the user's query counts from after the prefix; after EXECUTE it means nothing to them.
		return format.ShiftPosition(err, len(explain))
	})
	if prepared {
		err = cleanup(ctx, err, errors.New("deallocate prepared statement"), func(ctx context.Context) error {
			_, err := tx.Exec(ctx, "DEALLOCATE "+preparedName)
			return err
		})
	}
	return out, names, err
}
