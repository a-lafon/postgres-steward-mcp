package query

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/a-lafon/postgres-steward-mcp/internal/config"
	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testmcp"
)

// The definition of the tool states the limits of the server. Registering it logs the warnings of the function policy,
// in restricted mode only.
func TestRegister(t *testing.T) {
	const allow = "--allow-function=pg_terminate_backend"
	for _, tt := range []struct {
		flags                      []string
		write                      bool
		verb, bytes, rows, warning string
	}{
		{[]string{allow}, false, "a read-only", "32768", "default 100, at most 1000",
			"WARNING: restricted mode: " + allow + " re-enables functions denied by default\n"},
		{[]string{allow, "--access-mode=unrestricted", "--max-rows=10", "--max-rows-limit=50", "--max-bytes=2048"}, true,
			"any", "2048", "default 10, at most 50", ""},
	} {
		logs := test.Log(t)
		tools, err := json.Marshal(testmcp.New(t, Register, append(tt.flags, testmcp.NoDB)...).Tools(t))
		test.NoErr(t, err)
		test.Equal(t, logs.String(), tt.warning)
		test.Equal(t, string(tools), fmt.Sprintf(`[{"annotations":{"destructiveHint":%t,"idempotentHint":false,"openWorldHint":false,"readOnlyHint":%t,`+
			`"title":"Execute SQL"},"description":"Execute %s SQL query. Long cells are shortened; pass max_cell to read more. `+
			`The result is also capped at %s bytes, whatever max_rows says; the footer says so when it is cut.","inputSchema":{"properties":{`+
			`"max_cell":{"description":"Maximum characters per cell before it is shortened (default 200, at most 10000)","minimum":1,"type":"integer"},`+
			`"max_rows":{"description":"Maximum rows to return (%s)","minimum":1,"type":"integer"},`+
			`"sql":{"description":"SQL to run","type":"string"}},"required":["sql"],"type":"object"},"name":"execute_sql"}]`,
			tt.write, !tt.write, tt.verb, tt.bytes, tt.rows))
	}
}

func TestInvalidArguments(t *testing.T) {
	for _, mode := range []string{config.Restricted, config.Unrestricted} {
		c := testmcp.New(t, Register, "--access-mode="+mode, testmcp.NoDB)
		for args, want := range map[string]string{
			`{}`:                                  "invalid arguments: sql is required",
			`null`:                                "invalid arguments: sql is required",
			`{"sql":" \n\t"}`:                     "invalid arguments: sql is required",
			`{"sql":"SELECT 1","max_rows":0}`:     "invalid arguments: max_rows must be at least 1",
			`{"sql":"SELECT 1","max_rows":-3}`:    "invalid arguments: max_rows must be at least 1",
			`{"sql":"SELECT 1","max_rows":1001}`:  "invalid arguments: max_rows 1001 exceeds the server limit 1000",
			`{"sql":"SELECT 1","max_cell":0}`:     "invalid arguments: max_cell must be at least 1",
			`{"sql":"SELECT 1","max_cell":10001}`: "invalid arguments: max_cell 10001 exceeds the server limit 10000",
			`{"sql":"SELECT 1","limit":3}`:        `invalid arguments: unknown field "limit"`,
			`{"sql":"SELECT $1::int"}`:            "execute_sql takes no parameters: inline the values in the SQL (explain_query accepts $n)",
		} {
			test.Equal(t, c.Fails(t, "execute_sql", args), "ERROR: "+want, mode, " ", args)
		}
	}
}

// Each mode refuses these statements by itself, before any connection. The hint is for what unrestricted mode would run.
func TestRefusals(t *testing.T) {
	const (
		hint     = "; start the server with --access-mode=unrestricted to run it"
		syntax   = `syntax error: syntax error at or near "SELEC" (position 1)`
		activity = " is not allowed, since query texts carry the values of other sessions; get_top_queries shows them with literals and comments erased"
	)
	for _, tt := range []struct{ mode, sql, want string }{
		{config.Unrestricted, "SELEC 1", syntax},
		{config.Unrestricted, "-- nothing here", "empty query"},
		{config.Unrestricted, "SELECT 1; DELETE FROM t", "only one statement per call is allowed; send each statement in its own call"},
		{config.Restricted, "SELEC 1", syntax},
		{config.Restricted, "SELECT 1; DELETE FROM t", "restricted mode: only one statement per call is allowed"},
		{config.Restricted, "SELECT pg_read_file('/etc/passwd')", "restricted mode: function pg_read_file() is not allowed"},
		{config.Restricted, "SELECT query FROM pg_stat_statements", "restricted mode: pg_stat_statements" + activity},
		{config.Restricted, "DELETE FROM t", "restricted mode: DELETE statements are not allowed (allowed: SELECT, VALUES, TABLE, WITH, EXPLAIN, SHOW)" + hint},
	} {
		c := testmcp.New(t, Register, "--access-mode="+tt.mode, testmcp.NoDB)
		test.Equal(t, c.Fails(t, "execute_sql", args{SQL: tt.sql}), "ERROR: "+tt.want, tt.mode)
	}
}

// The limit is the one the runner reports, not the one of the flag.
func TestTimeoutHint(t *testing.T) {
	const timeout = "canceling statement due to statement timeout"
	for _, tt := range []struct{ message, hint, want string }{
		{timeout, "", "the statement timeout is 3s; bound the query with a WHERE on an indexed column or a LIMIT, or look at its plan first; " +
			"a cold cache can cause this, so a retry may succeed"},
		{timeout, "from PostgreSQL", "from PostgreSQL"},
		{"canceling statement due to user request", "", ""},
	} {
		sent := &pgconn.PgError{Code: "57014", Message: tt.message, Hint: tt.hint}
		x := &executor{}
		got, _ := errors.AsType[*pgconn.PgError](x.timeoutHint(fmt.Errorf("run: %w", &db.TimeoutError{Limit: "3s", Err: sent})))
		test.Equal(t, got.Hint, tt.want, tt.message)
		test.Equal(t, sent.Hint, tt.hint, "the error of pgx")
	}
}
