package format

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
)

// maxErrorBytes caps a rendered error.
const maxErrorBytes = 2000

// sqlError ties a failure to the statement that caused it, so that Error can point at the error position.
type sqlError struct {
	error
	sql string
}

func (e *sqlError) Unwrap() error { return e.error }

// WithSQL attaches the statement text to err; Error then shows the line holding a Postgres error position.
func WithSQL(err error, sql string) error {
	if err == nil {
		return nil
	}
	return &sqlError{err, sql}
}

// ShiftPosition makes the POSITION of a Postgres error relative to the user's statement, when the server sent it
// after a prefix of n characters (DECLARE … FOR, EXPLAIN (…), PREPARE … AS).
func ShiftPosition(err error, n int) error {
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok && int(pe.Position) > n {
		c := *pe
		c.Position -= int32(n) //nolint:gosec // G115: n < Position, an int32
		return &c
	}
	return err
}

// ctxRadius is the number of characters kept on each side of the error position in a long line.
const ctxRadius = 40

// sqlContext renders the psql-style context of a 1-based character position: "LINE n: <line>" and a caret line.
// A long line is cut around the position. It returns "" when the position is outside sql.
func sqlContext(sql string, pos int) string {
	r := []rune(sql)
	if pos < 1 || pos > len(r)+1 {
		return ""
	}
	before, after := string(r[:pos-1]), string(r[pos-1:])
	label := fmt.Sprintf("LINE %d: ", strings.Count(before, "\n")+1)
	left := []rune(before[strings.LastIndexByte(before, '\n')+1:])
	if len(left) > ctxRadius {
		left = append([]rune("..."), left[len(left)-ctxRadius:]...)
	}
	after, _, _ = strings.Cut(after, "\n")
	right := []rune(after)
	if len(right) > ctxRadius {
		right = append(right[:ctxRadius], []rune("...")...)
	}
	line := strings.NewReplacer("\r", " ", "\t", " ").Replace(string(left) + string(right))
	return label + line + "\n" + strings.Repeat(" ", len(label)+len(left)) + "^"
}

// denied matches the message of SQLSTATE 42501 on a table, a view, a foreign table or a schema. PostgreSQL names the
// relation without its schema. It checks USAGE on the schema before SELECT on the table, so the observer gets the one on
// a schema for every table outside public.
var denied = regexp.MustCompile(`^permission denied for (table|view|materialized view|foreign table|schema) (.+)$`)

// accessHint returns what to do about a privilege error of role, or "": the GRANT that opens a table or a schema it
// may not read, the role a DBA may not have created yet, or the CONNECTION LIMIT of the role it has reached.
func accessHint(pe *pgconn.PgError, role string) string {
	switch {
	case pe.Code == "42501":
		m := denied.FindStringSubmatch(pe.Message)
		if m == nil {
			return ""
		}
		const sent = "The rows of that table will then be sent to the model provider with the tool results."
		kind, name, quoted := m[1], m[2], pgx.Identifier{m[2]}.Sanitize()
		if kind == "schema" {
			return fmt.Sprintf("role %s may not use schema %s. A DBA can open one of its tables with "+
				"postgres-steward-mcp role --table %s.<table>, which grants USAGE ON SCHEMA %s and SELECT on that table. "+sent,
				role, name, name, quoted)
		}
		return fmt.Sprintf("role %s may not read %s. A DBA can open the whole table with GRANT SELECT ON %s TO %s "+
			"(schema-qualified, with USAGE on its schema; postgres-steward-mcp role --table prints both). "+sent,
			role, name, quoted, pgx.Identifier{role}.Sanitize())
	case pe.Code == "28P01": // only at connection time; PostgreSQL also says it for a role that does not exist
		return fmt.Sprintf("if this password comes from postgres-steward-mcp setup --request, the DBA may not have created role %s yet", role)
	case pe.Code == "53300" && strings.Contains(pe.Message, "for role"):
		return fmt.Sprintf("each server instance opens up to %d connections: the CONNECTION LIMIT of role %s must be %d times "+
			"the number of instances that share it (ALTER ROLE %s CONNECTION LIMIT <n>)",
			db.MaxConns, role, db.MaxConns, pgx.Identifier{role}.Sanitize())
	}
	return ""
}

// Error renders err for a tool result: "ERROR: ..." lines, at most 2000 bytes. A connection error is
// rendered as such even when it wraps a Postgres error. role is the role of the connection, named in the hint of a
// privilege error.
func Error(err error, role string) string {
	out := "ERROR: " + err.Error()
	line := func(label, text string) {
		if text != "" {
			out += "\n" + label + text
		}
	}
	pe, isPostgres := errors.AsType[*pgconn.PgError](err)
	if _, ok := errors.AsType[*pgproto3.ExceededMaxBodyLenErr](err); ok {
		out = fmt.Sprintf("ERROR: a row of the result is larger than %d MiB, more than the server reads in one piece "+
			"(the cells are cut much shorter anyway); select a shorter expression, such as left(col, 10000)", db.MaxRowBytes>>20)
	} else if ce, ok := errors.AsType[*db.ConnectError](err); ok {
		out = "ERROR: " + ce.Error()
		if isPostgres {
			hint := accessHint(pe, role)
			// Amazon RDS checks a token through PAM, whose refusal is a 28000, as is a missing line in pg_hba.conf.
			if ce.PasswordCommand && (pe.Code == "28P01" || pe.Code == "28000" && strings.Contains(pe.Message, "authentication failed")) {
				hint = fmt.Sprintf("the password came from --password-command: check that the command prints a valid one for role %s "+
					"(on Amazon RDS, a token for this host, port, role and region, and GRANT rds_iam TO %s)", role, pgx.Identifier{role}.Sanitize())
			}
			line("HINT: ", hint)
		}
	} else if isPostgres {
		out = "ERROR: " + pe.Message + " (SQLSTATE " + pe.Code + ")"
		position := ""
		if pe.Position > 0 {
			position = strconv.Itoa(int(pe.Position))
			if se, ok := errors.AsType[*sqlError](err); ok {
				line("", sqlContext(se.sql, int(pe.Position)))
			}
		}
		line("DETAIL: ", pe.Detail)
		line("HINT: ", cmp.Or(pe.Hint, accessHint(pe, role)))
		line("POSITION: ", position)
	}
	if len(out) > maxErrorBytes {
		out = out[:maxErrorBytes]
		for !utf8.ValidString(out) {
			out = out[:len(out)-1]
		}
	}
	return out
}
