// Package query holds the execute_sql tool: one SQL statement per call, checked in restricted mode,
// read through a server-side cursor so that results stay bounded.
package query

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/a-lafon/postgres-steward-mcp/internal/config"
	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/format"
	"github.com/a-lafon/postgres-steward-mcp/internal/safesql"
	"github.com/a-lafon/postgres-steward-mcp/internal/server"
)

// Register adds execute_sql to r.
func Register(r *server.Registry) {
	cfg := r.Config()
	x := &executor{cfg: cfg, db: r.DB(), policy: r.Policy()}
	restricted := cfg.AccessMode == config.Restricted
	query := "any SQL query"
	if restricted {
		query = "a read-only SQL query"
	}
	r.Add(server.Tool{
		Group: "query",
		Name:  "execute_sql",
		Title: "Execute SQL",
		Description: fmt.Sprintf("Execute %s. Long cells are shortened; pass max_cell to read more. "+
			"The result is also capped at %d bytes, whatever max_rows says; the footer says so when it is cut.", query, cfg.MaxBytes),
		Schema: fmt.Sprintf(`{"type":"object","properties":{`+
			`"sql":{"type":"string","description":"SQL to run"},`+
			`"max_rows":{"type":"integer","minimum":1,"description":"Maximum rows to return (default %d, at most %d)"},`+
			`"max_cell":{"type":"integer","minimum":1,"description":"Maximum characters per cell before it is shortened (default %d, at most %d)"}},`+
			`"required":["sql"]}`, cfg.MaxRows, cfg.MaxRowsLimit, cfg.MaxCell, cfg.MaxCellLimit),
		Writes:  !restricted,
		Handler: server.Handle(x.handle),
	})
}

type executor struct {
	cfg    *config.Config
	db     *db.DB
	policy *safesql.Policy
}

// args is the decoded input. An alias, so that a decoding error names the field without a Go type.
type args = struct {
	SQL     string `json:"sql"`
	MaxRows *int   `json:"max_rows"`
	MaxCell *int   `json:"max_cell"`
}

func (x *executor) handle(ctx context.Context, in args) (string, error) {
	if strings.TrimSpace(in.SQL) == "" {
		return "", errors.New("invalid arguments: sql is required")
	}
	lim := limits{rows: *cmp.Or(in.MaxRows, &x.cfg.MaxRows), cell: *cmp.Or(in.MaxCell, &x.cfg.MaxCell), bytes: x.cfg.MaxBytes}
	for _, arg := range []struct {
		name       string
		value, max int
	}{{"max_rows", lim.rows, x.cfg.MaxRowsLimit}, {"max_cell", lim.cell, x.cfg.MaxCellLimit}} {
		if arg.value < 1 {
			return "", fmt.Errorf("invalid arguments: %s must be at least 1", arg.name)
		}
		if arg.value > arg.max {
			return "", fmt.Errorf("invalid arguments: %s %d exceeds the server limit %d", arg.name, arg.value, arg.max)
		}
	}
	// Nothing ever binds values here, so a $n reaches Postgres as a bind error naming a prepared statement
	// the caller never wrote. Checked with the other argument bounds, before the access mode: it is the
	// contract of the tool, and a caller who fixes it still meets the refusal the mode owes them.
	if safesql.HasParams(in.SQL) {
		return "", errors.New("execute_sql takes no parameters: inline the values in the SQL (explain_query accepts $n)")
	}
	res, err := x.execute(ctx, in.SQL, lim)
	if err != nil {
		return "", format.WithSQL(timeoutHint(err), in.SQL)
	}
	if len(res.Columns) == 0 {
		return format.RenderTag(res.Tag, res.Elapsed), nil
	}
	res.Limit, res.CellLimit = lim.rows, x.cfg.MaxCellLimit
	return format.Render(res.Table, lim.bytes, lim.cell, res.Elapsed)
}

// timeoutHint adds the limit and what to do to a statement timeout, which says neither. It sets the Postgres
// HINT line, which format.Error already renders. A db.TimeoutError is also a cancel by a DBA or a standby conflict,
// so the message must say statement timeout too. It returns a copy: the PgError belongs to the chain pgx built. The
// limit is the one the transaction ran under, which a lower setting of the role or the database makes smaller than
// the flag.
func timeoutHint(err error) error {
	te, canceled := errors.AsType[*db.TimeoutError](err)
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok && canceled && strings.Contains(pe.Message, "statement timeout") && pe.Hint == "" {
		c := *pe
		c.Hint = fmt.Sprintf("the statement timeout is %s; bound the query with a WHERE on an indexed column or a LIMIT, or look at its plan first; a cold cache can cause this, so a retry may succeed", te.Limit)
		return &c
	}
	return err
}

// unrestrictedHint names the flag when unrestricted mode would have run sql, which is the whole
// difference for someone whose previous server ran in that mode by default. Parsing to exactly one
// statement is the condition, since that is all unrestricted mode asks of a statement. A denied
// function is the exception: those are denied because a read-only transaction does not stop them, so
// naming the flag that drops that transaction would advise undoing the protection just refused. The same
// holds for the views of other sessions' query texts, which the message already points to a tool for.
func unrestrictedHint(sql string, err error) error {
	var denied *safesql.DeniedFuncError
	var activity *safesql.ActivityError
	if errors.As(err, &denied) || errors.As(err, &activity) {
		return err
	}
	if count, _, cErr := safesql.Classify(sql); cErr != nil || count != 1 {
		return err
	}
	return fmt.Errorf("%w; start the server with --access-mode=unrestricted to run it", err)
}

// execute validates sql for the access mode, then runs it in the matching transaction.
func (x *executor) execute(ctx context.Context, sql string, lim limits) (result, error) {
	if x.cfg.AccessMode == config.Restricted {
		st, err := safesql.Check(sql, x.policy)
		if err != nil {
			return result{}, unrestrictedHint(sql, err)
		}
		// Read only and always rolled back: bounding the work the server does is the point.
		return x.runStatement(ctx, x.db.ReadOnly, sql, st, false /* drain */, lim)
	}
	count, kind, err := safesql.Classify(sql)
	switch {
	case err != nil:
		return result{}, err
	case count == 0:
		return result{}, errors.New("empty query")
	case count > 1:
		return result{}, errors.New("only one statement per call is allowed; send each statement in its own call")
	}
	// This transaction commits, so a statement whose rows have side effects must run to its end, truncated
	// output or not. Without a function call there is nothing to leave half done, and draining would make
	// every truncated SELECT pay for the rows nobody reads.
	// A call this text does not name is caught by fetchCursor, which asks the server what the statement has
	// already written.
	// shortcut: a hidden call that writes only past the first batch is named nowhere and has written nothing
	// to find, so such a statement is not drained; upgrade by resolving views, policies, operators, casts and
	// names written as fields (alias.f calls f(alias)) in the catalog, the way the restricted-mode gate does
	// for fields.
	return x.runStatement(ctx, x.db.ReadWrite, sql, safesql.Statement{Kind: kind}, kind == safesql.Select && safesql.HasFuncCall(sql), lim)
}
