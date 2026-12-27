//go:build integration

package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testmcp"
	"github.com/a-lafon/postgres-steward-mcp/internal/testpg"
)

// unreachable is a database that nothing serves.
const unreachable = "postgres://pgdba_ro:pgdba@127.0.0.1:1/pgdba?sslmode=disable"

var binary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "pgdba-bin-")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	binary = filepath.Join(dir, "postgres-steward-mcp")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		panic(fmt.Sprintf("build: %v\n%s", err, out))
	}
	m.Run()
}

// command is the binary with args and no DATABASE_URI, killed after one minute or when the test ends.
func command(t *testing.T, args ...string) *exec.Cmd {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = append(os.Environ(), "DATABASE_URI=")
	return cmd
}

// result is how a run of the binary ended, and what it wrote.
type result struct {
	code           int
	stdout, stderr string
}

// finish runs the binary until it ends by itself.
func finish(t *testing.T, args ...string) result {
	cmd := command(t, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	_ = cmd.Run()
	return result{cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()}
}

// proc is the binary behind an MCP client, over stdio: a line of stdout that is not a message of the protocol ends the
// session.
type proc struct {
	*testmcp.Client
	cmd    *exec.Cmd
	stderr *test.Buffer
}

func start(t *testing.T, args ...string) *proc {
	t.Helper()
	p := &proc{cmd: command(t, args...), stderr: &test.Buffer{}}
	p.cmd.Stderr = p.stderr
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(context.Background(),
		&mcp.CommandTransport{Command: p.cmd}, &mcp.ClientSessionOptions{ProtocolVersion: "2025-06-18"})
	if err != nil {
		t.Fatalf("%v; stderr: %s", err, p.stderr)
	}
	p.Client = &testmcp.Client{Session: cs}
	t.Cleanup(func() { p.stop(t) })
	return p
}

// stop closes stdin, on which the server must exit with status 0, and returns all it wrote on stderr.
func (p *proc) stop(t *testing.T) string {
	t.Helper()
	test.NoErr(t, p.Session.Close())
	return p.stderr.String()
}

// logs waits for line on stderr: the audit of the role runs beside the calls.
func (p *proc) logs(t *testing.T, line string) {
	t.Helper()
	test.Eventually(t, line, func() bool { return strings.Contains(p.stderr.String(), line) })
}

// The runs that end before serving.
func TestExitStatus(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want result
	}{
		{[]string{"--version"}, result{0, "postgres-steward-mcp dev\n", ""}},
		{nil, result{2, "", "error: no database URI: pass it as an argument or set DATABASE_URI\n"}},
		{[]string{"--tools=schema,foo", "postgres://u@h/db"}, result{2, "",
			"error: --tools: unknown group \"foo\" (valid: schema, query, explain, stats, health, index, locks, all)\n"}},
		{[]string{"--transport=streamable-http", "--host=0.0.0.0", "postgres://u@h/db"}, result{2, "",
			"error: --host 0.0.0.0: binding a non-loopback address requires --allow-remote\n"}},
		{[]string{"--password-command=echo x", "postgres://u@h/db"}, result{2, "",
			"error: --password-command: the connection must require TLS, or the password could travel in clear: add sslmode=verify-full " +
				"to the database URI, with sslrootcert for the certificate of the provider\n"}},
	} {
		test.Equal(t, finish(t, tt.args...), tt.want, tt.args)
	}
}

// The server ends with status 0 when its client closes stdin, and on SIGTERM while idle, over stdio and HTTP.
func TestStops(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	test.NoErr(t, err)
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	test.NoErr(t, ln.Close())
	overHTTP, stderr := command(t, "--transport=streamable-http", "--port="+port, testpg.RO(t)), &test.Buffer{}
	overHTTP.Stderr = stderr
	test.NoErr(t, overHTTP.Start())
	test.Eventually(t, "the HTTP server", func() bool {
		return strings.Contains(stderr.String(), "listening on http://127.0.0.1:"+port+"/mcp\n")
	})
	closed, killed := start(t, testpg.RO(t)), start(t, testpg.RO(t))

	for name, stop := range map[string]func() error{
		"stdin closed":       closed.Session.Close,
		"SIGTERM over stdio": func() error { _ = killed.cmd.Process.Signal(syscall.SIGTERM); return killed.Session.Wait() },
		"SIGTERM over HTTP":  func() error { _ = overHTTP.Process.Signal(syscall.SIGTERM); return overHTTP.Wait() },
	} {
		begin := time.Now()
		if err := stop(); err != nil || time.Since(begin) > 2*time.Second {
			t.Errorf("%s: %v after %v, want status 0 within 2 s", name, err, time.Since(begin))
		}
	}
}

func TestDatabaseDownAtStartup(t *testing.T) {
	p := start(t, unreachable)
	p.Tools(t)
	test.Match(t, p.Fails(t, "list_schemas", nil), `\AERROR: cannot connect to the database: `)
}

func TestListSchemasEndToEnd(t *testing.T) {
	p := start(t, testpg.RO(t))
	test.Equal(t, p.Session.InitializeResult().ServerInfo.Name, "postgres-steward-mcp")
	test.Match(t, p.OK(t, "list_schemas", nil),
		`\A-- 1 schema not readable by pgdba_ro: no_usage\nschema_name,owner,type,tables\n(.*\n)*public,(.*\n)*-- \d+ rows, [\d.]+ m?s\n\z`)
	test.Equal(t, p.Fails(t, "list_schemas", `{"foo": 1}`), `ERROR: invalid arguments: unknown field "foo"`)
}

func TestUnrestrictedWarning(t *testing.T) {
	p := start(t, "--access-mode=unrestricted", testpg.RO(t))
	p.OK(t, "list_schemas", nil)
	test.Contains(t, p.stop(t), "WARNING: unrestricted mode: tools can modify the database; use a read-only role or "+
		"--access-mode=restricted outside development\n")
}

// Neither the tool nor the log, whose first line says what the server is and where it connects, shows the password.
func TestPasswordNeverLogged(t *testing.T) {
	p := start(t, login(testpg.RO(t), "pgdba_ro", "wrongpw-xyz-123"))
	text := p.Fails(t, "list_schemas", nil)
	test.Match(t, text, `\AERROR: cannot connect to the database: `)
	test.Lacks(t, text, "wrongpw-xyz-123")
	test.Like(t, p.stop(t), "postgres-steward-mcp dev: target pgdba_ro@localhost:<n>/pgdba, access mode restricted, transport stdio\n"+
		"call tool=list_schemas ms=<n> status=error sqlstate=28P01\n")
}

// What the password command writes on stderr can hold a secret: it goes to the log, not to the model.
func TestPasswordCommandFailure(t *testing.T) {
	p := start(t, "--password-command", "echo secret-detail >&2; exit 3", "postgres://pgdba_ro@localhost:1/pgdba?sslmode=require")
	test.Equal(t, p.Fails(t, "list_schemas", nil), "ERROR: cannot connect to the database: the password command failed (exit status 3); "+
		"what it wrote on stderr is in the log of the server")
	test.Contains(t, p.stop(t), "password command: secret-detail\n")
}

func TestNoConnectionBeforeFirstCall(t *testing.T) {
	name := testpg.TempDB(t) // where the sessions of other tests, still closing, are not counted
	admin := testpg.Conn(t, testpg.Admin(t))
	connected := func() bool {
		return testpg.Get[bool](t, admin, "SELECT EXISTS (SELECT FROM pg_stat_activity WHERE datname = $1)", name)
	}
	p := start(t, testpg.DSN(testpg.RO(t), name))
	p.Tools(t)
	test.Equal(t, connected(), false, "after tools/list")
	p.OK(t, "list_schemas", nil)
	test.Equal(t, connected(), true, "after the first call")
}

// The fixture is a primary: a function found before the one of PostgreSQL says that it is a replica.
func TestReplicaNote(t *testing.T) {
	const note = "-- this server is a replica: the scans, statements, dead rows and locks of the primary are not counted here\n"
	admin := testpg.Conn(t, testpg.Admin(t))
	testpg.Exec(t, admin, "CREATE SCHEMA replica_it", "GRANT USAGE ON SCHEMA replica_it TO pgdba_ro",
		"CREATE FUNCTION replica_it.pg_is_in_recovery() RETURNS boolean LANGUAGE sql AS 'SELECT true'")
	t.Cleanup(func() { testpg.Exec(t, admin, "DROP SCHEMA replica_it CASCADE") })
	primary := testpg.RO(t)
	replica := primary + "&search_path=replica_it,pg_catalog,public"
	for _, tool := range []string{"get_top_queries", "analyze_db_health", "analyze_workload_indexes", "analyze_locks"} {
		test.Lacks(t, start(t, primary).OK(t, tool, nil), "replica:")
		text := start(t, "--max-bytes=1024", replica).OK(t, tool, nil)
		test.Match(t, text, `\A`+note)
		test.Equal(t, len(text) <= 1024, true, tool, " keeps to --max-bytes")
	}
}

// A refused statement never reaches PostgreSQL, so the call log is the only trace of it: it names the rule, whether
// the text of the statement or the catalog decided, and not the statement.
func TestRefusalInCallLog(t *testing.T) {
	testpg.SecurityDefiner(t)
	p := start(t, testpg.RO(t))
	want := ""
	for _, tt := range [][3]string{
		{"execute_sql", "DROP TABLE secret_table", "refused rule=statement:DROP"},
		{"execute_sql", "SELECT pg_read_file('secret_file')", "refused rule=function:pg_read_file"},
		{"execute_sql", "SELECT secdef_it.peek_stable()", "refused rule=security-definer:secdef_it.peek_stable"},
		{"explain_query", "SELECT secdef_it.peek_stable()", "refused rule=security-definer:secdef_it.peek_stable"},
		{"explain_query", "SELECT query FROM pg_stat_activity", "refused rule=activity:pg_stat_activity"},
		{"execute_sql", "SELECT v FROM secdef_it.secret", "error sqlstate=42501"}, // refused by PostgreSQL
	} {
		p.Fails(t, tt[0], map[string]string{"sql": tt[1]})
		want += "call tool=" + tt[0] + " ms=<n> status=" + tt[2] + "\n"
	}
	log := p.stop(t)
	test.Like(t, strings.Join(regexp.MustCompile(`(?m)^call .*\n`).FindAllString(log, -1), ""), want)
	test.Lacks(t, log, "secret")
}
