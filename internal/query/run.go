package query

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/a-lafon/postgres-steward-mcp/internal/format"
	"github.com/a-lafon/postgres-steward-mcp/internal/safesql"
)

const (
	cursorName    = "steward_cursor"
	declarePrefix = "DECLARE " + cursorName + " NO SCROLL CURSOR FOR "
)

// result is what one statement returned: at most limits.rows rows, or a command tag when it has no columns.
type result struct {
	format.Table
	Tag     string
	Elapsed time.Duration
}

// limits bound one statement: the rows it may return, the code points one cell may keep, and the bytes all the
// cells kept may take. The byte bound is the renderer's own, so a result stopped by it was going to be
// truncated by the renderer anyway.
type limits struct{ rows, cell, bytes int }

// txRunner is db.DB.ReadOnly or db.DB.ReadWrite.
type txRunner func(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error

// runStatement runs sql, already read as st, in a transaction started by run: a SELECT goes through a cursor, drained
// to its end when drain is set.
func (x *executor) runStatement(ctx context.Context, run txRunner, sql string, st safesql.Statement, drain bool, lim limits) (result, error) {
	var res result
	err := run(ctx, func(ctx context.Context, tx pgx.Tx) error {
		// The gate settles the calls in the very transaction about to run the statement: the names then resolve against
		// the same search_path, and nothing can be created in between.
		if err := safesql.Gate(ctx, tx, st.Unresolved, st.Executes()); err != nil {
			return err
		}
		vectors, err := x.db.VectorTypes(ctx, tx)
		if err != nil {
			return err
		}
		hidden, err := x.db.HiddenRows(ctx, tx)
		if err != nil {
			return err
		}
		start := time.Now()
		if st.Kind == safesql.Select {
			res, err = fetchCursor(ctx, tx, sql, drain, lim, vectors)
		} else {
			res, err = collect(ctx, tx, sql, lim, vectors)
		}
		res.Elapsed = time.Since(start)
		res.Prefix = hiddenNote(sql, hidden, x.db.Role())
		return err
	})
	return res, err
}

// hiddenNote names the tables of sql of which row-level security may hide rows from role, or returns "". PostgreSQL
// leaves these rows out without a word, and an agent then answers that they do not exist.
// shortcut: the view of an owner whom a policy limits is not named, ask PostgreSQL about its owner when someone has one.
func hiddenNote(sql string, hidden map[[2]string]bool, role string) string {
	if len(hidden) == 0 {
		return ""
	}
	rels, _ := safesql.Relations(sql) // sql has been parsed before
	var names []string
	for _, r := range rels {
		if name := format.Field(r.Name); hidden[[2]string{r.Schema, r.Name}] && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if names == nil {
		return ""
	}
	return fmt.Sprintf("-- row-level security limits what role %s sees in %s: rows may exist that this result leaves out",
		format.Field(role), strings.Join(names, ", "))
}

// fetchCursor declares a cursor on sql and fetches limits.rows+1 rows, so the server computes no more than that.
// When drain is set the rest of the cursor is run and discarded, so that a statement whose rows have side
// effects is not committed half done.
func fetchCursor(ctx context.Context, tx pgx.Tx, sql string, drain bool, lim limits, vectors map[uint32]bool) (result, error) {
	if _, err := tx.Exec(ctx, declarePrefix+sql); err != nil {
		return result{}, format.ShiftPosition(err, len(declarePrefix))
	}
	res, err := collect(ctx, tx, fmt.Sprintf("FETCH FORWARD %d FROM %s", lim.rows+1, cursorName), lim, vectors)
	if err == nil && res.More && !drain {
		// A view, an RLS policy, an operator or a cast hides its function calls from the statement text, so ask
		// the server instead: rows already written mean the statement must run to its end. It has to be the
		// written rows, not pg_current_xact_id_if_assigned(): SELECT ... FOR UPDATE assigns a transaction id to
		// write the locker into xmax, and draining on that would lock every row of a truncated read. The _user_
		// view for the same reason, _all_ counts catalog writes a plain FOR UPDATE makes on its own.
		err = tx.QueryRow(ctx, "SELECT coalesce(sum(n_tup_ins + n_tup_upd + n_tup_del), 0) > 0 FROM pg_stat_xact_user_tables").Scan(&drain)
	}
	if err == nil && drain {
		_, err = tx.Exec(ctx, "MOVE FORWARD ALL IN "+cursorName)
	}
	if err == nil && len(res.Columns) == 0 {
		res.Tag = fmt.Sprintf("SELECT %d", len(res.Rows))
	}
	return res, err
}

// collect runs sql and keeps at most limits.rows rows, each cell cut to what the renderer can show and the whole
// within the byte budget; rows.Close drains the rest. Cutting here is what keeps a result of large values
// bounded: a cell kept whole is held whole, however little of it is rendered.
// vectors are the OIDs of pgvector's types, whose cells are summarized.
func collect(ctx context.Context, tx pgx.Tx, sql string, lim limits, vectors map[uint32]bool) (result, error) {
	rows, err := tx.Query(ctx, sql)
	if err != nil {
		return result{}, err
	}
	defer rows.Close()
	var res result
	summarize := map[int]func(string) (string, bool){} // by column, for those whose cells are not kept as they are
	for i, fd := range rows.FieldDescriptions() {
		res.Columns = append(res.Columns, fd.Name)
		switch {
		case fd.DataTypeOID == pgtype.TSVectorOID:
			summarize[i] = format.SummarizeTSVector
		case vectors[fd.DataTypeOID]:
			summarize[i] = format.SummarizeVector
		}
	}
	size, seen := 0, 0
	for rows.Next() {
		seen++
		if len(res.Rows) == lim.rows || size > lim.bytes {
			continue
		}
		raw := rows.RawValues()
		row := make([]format.Cell, len(raw))
		short := make([]bool, len(raw))
		for i, v := range raw {
			if v != nil {
				if summarize[i] != nil {
					if s, ok := summarize[i](string(v)); ok {
						v = []byte(s)
					}
				}
				row[i], short[i] = format.Cut(v, lim.cell) // keeps an empty value distinct from NULL
				size += len(row[i])
			}
		}
		res.Rows = append(res.Rows, row)
		res.Shortened = append(res.Shortened, short)
	}
	if err := rows.Err(); err != nil {
		return result{}, err
	}
	// Rows left behind by either bound: the byte budget stops before the row limit does, and a caller that
	// must not commit a statement half done has only More to tell it that rows went unread.
	res.More = seen > len(res.Rows)
	if len(res.Columns) == 0 {
		res.Tag = rows.CommandTag().String()
	}
	return res, nil
}
