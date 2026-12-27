package server_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/a-lafon/postgres-steward-mcp/internal/safesql"
	"github.com/a-lafon/postgres-steward-mcp/internal/server"
	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testmcp"
)

type input struct {
	Q string `json:"q"`
}

func tool(group, name string, h func(context.Context, input) (string, error)) server.Tool {
	return server.Tool{Group: group, Name: name, Title: "Title " + name, Schema: `{"type":"object"}`, Handler: server.Handle(h)}
}

func with(tools ...server.Tool) func(*server.Registry) {
	return func(r *server.Registry) {
		for _, t := range tools {
			r.Add(t)
		}
	}
}

func hello(context.Context, input) (string, error) { return "hello", nil }

func TestInitialize(t *testing.T) {
	for args, mode := range map[string]string{
		"--access-mode=restricted":   "restricted (read-only)",
		"--access-mode=unrestricted": "unrestricted (read-write)",
	} {
		res := testmcp.New(t, with(), args, testmcp.NoDB).Session.InitializeResult()
		test.Equal(t, res.ServerInfo.Name+" "+res.ServerInfo.Version, "postgres-steward-mcp test")
		test.Equal(t, res.Instructions, "PostgreSQL tools for one database. Access mode: "+mode+`.
Tabular results are CSV with a header row; NULL is \N. In values, \n \r \t are control characters and \\ is a backslash.
A tsvector is shown as [tsvector: <n> lexemes] and a vector (pgvector) as [vector: <n> dims]; select col::text to read it.
The last line starts with "--" and reports row count, truncation and timing.
If a result is truncated, refine the query (WHERE, LIMIT, aggregates) rather than asking for more rows.
A long cell is cut and ends with …[+<n> chars]; execute_sql takes max_cell to read more of it.
When a column holds jsonb or long text, pass max_cell on the first call: reading the same row twice costs more than one wider call.`)
	}
}

func TestGroupsAndAnnotations(t *testing.T) {
	write := tool("schema", "b", hello)
	write.Writes = true
	c := testmcp.New(t, with(tool("schema", "a", hello), write, tool("query", "c", hello)), "--tools=schema", testmcp.NoDB)
	var got []string
	for _, tl := range c.Tools(t) {
		a := tl.Annotations
		got = append(got, fmt.Sprintf("%s: %s, read-only %t, destructive %t, open world %t", tl.Name, a.Title, a.ReadOnlyHint, *a.DestructiveHint, *a.OpenWorldHint))
	}
	test.Equal(t, got, []string{
		"a: Title a, read-only true, destructive false, open world false",
		"b: Title b, read-only false, destructive true, open world false",
	})
	if _, err := c.Session.CallTool(context.Background(), &mcp.CallToolParams{Name: "c"}); err == nil {
		t.Error("calling a disabled tool succeeded, want a protocol error")
	}
}

func TestNameRegisteredTwice(t *testing.T) {
	defer func() { test.Equal(t, recover(), any(`server: tool "a" registered twice`)) }()
	testmcp.New(t, with(tool("schema", "a", hello), tool("query", "a", hello)), "--tools=query", testmcp.NoDB)
}

// Each call logs one line, without the arguments. The name in a rule is the one the client wrote: it must not break
// the line, forge another or fill the log.
func TestCalls(t *testing.T) {
	long := strings.Repeat("a", 60)
	policy, err := safesql.NewPolicy(nil, nil)
	test.NoErr(t, err)
	refused := func(sql string) error {
		_, err := safesql.Check(sql, policy)
		return fmt.Errorf("%w; hint", err)
	}
	for _, tt := range []struct {
		name, args string
		err        error
		text, log  string
	}{
		{name: "success", text: "hello", log: "status=ok bytes=5"},
		{name: "unknown argument", args: `{"foo":1}`, text: `ERROR: invalid arguments: unknown field "foo"`, log: "status=error"},
		{name: "error", err: errors.New("secret"), text: "ERROR: secret", log: "status=error"},
		{name: "postgres error", err: fmt.Errorf("run: %w", &pgconn.PgError{Code: "22P02", Message: `invalid "secret"`}),
			text: `ERROR: invalid "secret" (SQLSTATE 22P02)`, log: "status=error sqlstate=22P02"},
		{name: "refusal", err: refused("DROP TABLE secret"), log: "status=refused rule=statement:DROP"},
		{name: "refusal in two words", err: refused("CREATE TABLE secret (id int)"), log: `status=refused rule="statement:CREATE TABLE"`},
		{name: "forged line", err: refused("SELECT \"lo_\ncall tool=x ms=0 status=ok\"('secret')"), log: `status=refused rule="function:lo_\ncall tool=x ms=0 status=ok"`},
		{name: "quote", err: refused(`SELECT "lo_""x"()`), log: `status=refused rule="function:lo_\"x"`},
		{name: "equals sign", err: refused(`SELECT "lo_=x"()`), log: `status=refused rule="function:lo_=x"`},
		{name: "not ASCII", err: refused(`SELECT "lo_é"()`), log: `status=refused rule="function:lo_é"`},
		{name: "long name", err: refused("SELECT " + strings.Repeat(long+".", 5) + "lo_get(1)"),
			log: `status=refused rule="function:` + long + "." + long + "." + long[:19] + `…[+170 chars]"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			logs := test.Log(t)
			c := testmcp.New(t, with(tool("query", "t", func(context.Context, input) (string, error) { return "hello", tt.err })), testmcp.NoDB)
			text, isErr := c.Call(t, "t", cmp.Or(tt.args, "{}"))
			test.Equal(t, isErr, tt.text != "hello")
			if tt.text != "" {
				test.Equal(t, text, tt.text)
			}
			test.Like(t, logs.String(), "call tool=t ms=<n> "+tt.log+"\n")
		})
	}
}

func TestHandleArguments(t *testing.T) {
	h := server.Handle(func(_ context.Context, in input) (string, error) { return "q=" + in.Q, nil })
	for args, want := range map[string]string{"": "q=", " ": "q=", "null": "q=", "{}": "q=", `{"q":"a"}`: "q=a"} {
		got, err := h(context.Background(), []byte(args))
		test.NoErr(t, err)
		test.Equal(t, got, want, args)
	}
	for args, want := range map[string]string{`{"q":`: "unexpected EOF", `{"q":1}`: "cannot unmarshal number"} {
		_, err := h(context.Background(), []byte(args))
		test.Err(t, err, "invalid arguments: ")
		test.Err(t, err, want)
	}
}

// Three tools ask for the policy: it is built once, and logs each warning once, in restricted mode only.
func TestPolicyBuiltOnce(t *testing.T) {
	const pattern, warning = "--allow-function=pg_terminate_backend", " re-enables functions denied by default\n"
	for mode, want := range map[string]string{
		"unrestricted": "",
		"restricted":   "WARNING: restricted mode: " + pattern + warning + "WARNING: restricted mode: --allow-function=pg_cancel_backend" + warning,
	} {
		logs := test.Log(t)
		reg := testmcp.New(t, with(), "--access-mode="+mode, pattern, "--allow-function=pg_cancel_backend", pattern, testmcp.NoDB).Reg
		if first := reg.Policy(); first == nil || first != reg.Policy() {
			t.Errorf("%s: Policy did not return the same policy twice", mode)
		}
		test.Equal(t, logs.String(), want, mode)
	}
}
