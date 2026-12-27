//go:build integration

package main

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/url"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/a-lafon/postgres-steward-mcp/internal/testpg"
)

// adminExec runs each statement as postgres on dsn, in its own Exec.
func adminExec(t *testing.T, dsn string, stmts ...string) {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(ctx) }()
	for _, s := range stmts {
		if _, err := c.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// roleDB creates a database with two tables, one in a schema of its own, both fed by a sequence, and with CONNECT
// revoked from PUBLIC. It then runs the script of the role subcommand called with args, as postgres, and returns
// the DSN of role name on that database. The role is dropped when the test ends, after the database.
func roleDB(t *testing.T, name string, args ...string) string {
	t.Helper()
	t.Cleanup(func() {
		adminExec(t, testpg.Admin(t), "DROP OWNED BY "+name, "DROP ROLE "+name)
	})
	db := testpg.TempDB(t)
	admin := testpg.DSN(testpg.Admin(t), db)
	adminExec(t, admin,
		"REVOKE CONNECT ON DATABASE "+db+" FROM PUBLIC",
		"CREATE EXTENSION pg_stat_statements",
		"CREATE TABLE public.secret (id serial PRIMARY KEY, v text)",
		"INSERT INTO public.secret (v) VALUES ('s1'), ('s2')",
		"CREATE SCHEMA app",
		"CREATE TABLE app.orders (id bigserial PRIMARY KEY, total int)",
		"INSERT INTO app.orders (total) SELECT g FROM generate_series(1, 100) g",
		"ANALYZE")
	out, err := exec.Command(binary, append([]string{"role", "--name", name}, args...)...).Output()
	if err != nil {
		t.Fatalf("role %v: %v", args, err)
	}
	adminExec(t, admin, string(out), "ALTER ROLE "+name+" PASSWORD 'pgdba'")
	u, err := url.Parse(testpg.DSN(testpg.RO(t), db))
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(name, "pgdba")
	return u.String()
}

func TestRoleObserver(t *testing.T) {
	dsn := roleDB(t, "role_observer")
	p := start(t, "--require-observer", dsn)
	p.initialize()

	isErr, text := p.callTool("execute_sql", map[string]any{"sql": "SELECT * FROM public.secret"})
	want := "ERROR: permission denied for table secret (SQLSTATE 42501)\n" +
		`HINT: role role_observer may not read secret. A DBA can open the whole table with GRANT SELECT ON "secret" TO "role_observer" ` +
		"(schema-qualified, with USAGE on its schema; postgres-steward-mcp role --table prints both). " +
		"The rows of that table will then be sent to the model provider with the tool results."
	if !isErr || text != want {
		t.Errorf("execute_sql = %v %q", isErr, text)
	}
	// Outside public, PostgreSQL refuses the schema before the table: the hint names the schema.
	isErr, text = p.callTool("explain_query", map[string]any{"sql": "SELECT * FROM app.orders"})
	want = "HINT: role role_observer may not use schema app. A DBA can open one of its tables with " +
		`postgres-steward-mcp role --table app.<table>, which grants USAGE ON SCHEMA "app" and SELECT on that table. ` +
		"The rows of that table will then be sent to the model provider with the tool results."
	if !isErr || !strings.HasPrefix(text, "ERROR: permission denied for schema app (SQLSTATE 42501)") || !strings.Contains(text, want) {
		t.Errorf("explain_query = %v %q", isErr, text)
	}
	// What the observer level keeps: the schema, the sequences (through their own grant), the health checks.
	if isErr, text = p.callTool("get_object_details", map[string]any{"schema_name": "app", "object_name": "orders", "object_type": "table"}); isErr || !strings.HasPrefix(text, "table app.orders:") {
		t.Errorf("get_object_details = %v %q", isErr, text)
	}
	if isErr, text = p.callTool("list_objects", map[string]any{"schema_name": "app", "object_type": "sequence"}); isErr || !strings.Contains(text, "\norders_id_seq,bigint,100,") {
		t.Errorf("list_objects sequence = %v %q", isErr, text)
	}
	if isErr, text = p.callTool("analyze_db_health", map[string]any{"health_type": "sequence,connection"}); isErr || strings.Contains(text, "not checked") || strings.Contains(text, "hidden") {
		t.Errorf("analyze_db_health = %v %q", isErr, text)
	}
	if isErr, text = p.callTool("get_top_queries", map[string]any{"limit": 1}); isErr || strings.Contains(text, "hidden") {
		t.Errorf("get_top_queries = %v %q", isErr, text)
	}
	if got := p.waitStderr("tables and views"); !strings.Contains(got, "role role_observer: reads 0 of 2 tables and views\n") || strings.Contains(got, "WARNING") {
		t.Errorf("stderr = %q", got)
	}

	// The role writes nothing even when a session turns read-only off, and its defaults are set.
	ctx := context.Background()
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(ctx) }()
	var ro, timeout string
	if err := c.QueryRow(ctx, "SELECT current_setting('default_transaction_read_only'), current_setting('statement_timeout')").Scan(&ro, &timeout); err != nil || ro != "on" || timeout != "30s" {
		t.Errorf("defaults = %q %q, %v", ro, timeout, err)
	}
	// Its statements are logged and its temporary files limited, and unlike the two defaults above a session cannot
	// change that.
	var logged, temp string
	if err := c.QueryRow(ctx, "SELECT current_setting('log_statement'), current_setting('temp_file_limit')").Scan(&logged, &temp); err != nil || logged != "all" || temp != "1GB" {
		t.Errorf("log_statement, temp_file_limit = %q %q, %v", logged, temp, err)
	}
	for _, s := range []string{
		"SET log_statement = 'none'", "SELECT set_config('log_statement', 'none', true)",
		"SET temp_file_limit = -1", "SELECT set_config('temp_file_limit', '-1', true)",
	} {
		if _, err := c.Exec(ctx, s); err == nil || !strings.Contains(err.Error(), "42501") {
			t.Errorf("%s: err = %v, want SQLSTATE 42501", s, err)
		}
	}
	if _, err := c.Exec(ctx, "SET default_transaction_read_only = off"); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"INSERT INTO app.orders (total) VALUES (1)", "CREATE TABLE app.mine (id int)", "SELECT nextval('app.orders_id_seq')", "ALTER ROLE role_observer SET temp_file_limit = -1"} {
		if _, err := c.Exec(ctx, s); err == nil || !strings.Contains(err.Error(), "42501") {
			t.Errorf("%s: err = %v, want SQLSTATE 42501", s, err)
		}
	}

	// The limit holds in a tool call. Lowered here, so that the test does not write 1 GB.
	adminExec(t, testpg.Admin(t), "ALTER ROLE role_observer SET temp_file_limit = '1MB'")
	p = start(t, dsn)
	p.initialize()
	if isErr, text = p.callTool("execute_sql", map[string]any{"sql": "SELECT g FROM generate_series(1, 1000000) AS g ORDER BY g DESC"}); !isErr || !strings.Contains(text, "SQLSTATE 53400") {
		t.Errorf("sort over temp_file_limit = %v %q", isErr, text)
	}
}

func TestRoleOpenTable(t *testing.T) {
	dsn := roleDB(t, "role_open", "--table", "app.orders")
	p := start(t, dsn)
	p.initialize()
	if isErr, text := p.callTool("execute_sql", map[string]any{"sql": "SELECT count(*) FROM app.orders"}); isErr || !strings.HasPrefix(text, "count\n100\n") {
		t.Errorf("opened table = %v %q", isErr, text)
	}
	if isErr, text := p.callTool("explain_query", map[string]any{"sql": "SELECT * FROM app.orders WHERE total = 1"}); isErr {
		t.Errorf("explain_query on the opened table: %q", text)
	}
	if isErr, text := p.callTool("execute_sql", map[string]any{"sql": "SELECT * FROM public.secret"}); !isErr || !strings.Contains(text, "SQLSTATE 42501") {
		t.Errorf("table not opened = %v %q", isErr, text)
	}
	if got := p.waitStderr("tables and views"); !strings.Contains(got, "role role_open: reads 1 of 2 tables and views: app.orders\n") {
		t.Errorf("stderr = %q", got)
	}

	refused := start(t, "--require-observer", dsn)
	if code, ok := refused.wait(10 * time.Second); !ok || code != 1 {
		t.Fatalf("exit code = %d, exited = %v, want 1", code, ok)
	}
	want := "error: --require-observer: role role_open: reads 1 of 2 tables and views: app.orders; the observer level reads none (postgres-steward-mcp role --help)\n"
	// The audit the check's connection starts may log its own line before the process exits, but no failure: the
	// refusal closed its pool.
	if got := refused.stderr.String(); !strings.Contains(got, want) || strings.Contains(got, "role audit failed") {
		t.Errorf("stderr = %q, want it to contain %q and no audit failure", got, want)
	}
}

// On a database where PUBLIC has no USAGE on schema public, which holds pg_stat_statements and hypopg, the
// script gives the role USAGE on that schema, so that get_top_queries and the hypothetical indexes still work.
func TestRoleExtensionSchemaWithoutPublicUsage(t *testing.T) {
	const name = "role_extschema"
	t.Cleanup(func() {
		adminExec(t, testpg.Admin(t), "DROP OWNED BY "+name, "DROP ROLE "+name)
	})
	db := testpg.TempDB(t)
	admin := testpg.DSN(testpg.Admin(t), db)
	adminExec(t, admin,
		"REVOKE USAGE ON SCHEMA public FROM PUBLIC",
		"CREATE EXTENSION pg_stat_statements",
		"CREATE EXTENSION hypopg",
		"CREATE SCHEMA app",
		"CREATE TABLE app.orders (id bigserial PRIMARY KEY, total int)",
		"INSERT INTO app.orders (total) SELECT g FROM generate_series(1, 100) g",
		"ANALYZE")
	out, err := exec.Command(binary, "role", "--name", name, "--table", "app.orders").Output()
	if err != nil {
		t.Fatalf("role: %v", err)
	}
	adminExec(t, admin, string(out), "ALTER ROLE "+name+" PASSWORD 'pgdba'")
	u, err := url.Parse(testpg.DSN(testpg.RO(t), db))
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(name, "pgdba")
	p := start(t, u.String())
	p.initialize()
	if isErr, text := p.callTool("get_top_queries", map[string]any{"limit": 1}); isErr {
		t.Errorf("get_top_queries: %q", text)
	}
	if isErr, text := p.callTool("explain_query", map[string]any{"sql": "SELECT * FROM app.orders WHERE total = 1",
		"hypothetical_indexes": []any{map[string]any{"table": "app.orders", "columns": []any{"total"}}}}); isErr {
		t.Errorf("explain_query with a hypothetical index: %q", text)
	}
}

// The flag checks before serving: a database it cannot reach is a refusal too, not a start.
func TestRequireObserverUnreachable(t *testing.T) {
	p := start(t, "--require-observer", "postgres://pgdba_ro:pgdba@127.0.0.1:1/pgdba?sslmode=disable")
	if code, ok := p.wait(15 * time.Second); !ok || code != 1 {
		t.Fatalf("exit code = %d, exited = %v, want 1", code, ok)
	}
	if got := p.stderr.String(); !strings.Contains(got, "error: --require-observer: cannot check the role: cannot connect to the database:") {
		t.Errorf("stderr = %q", got)
	}
}

// TestRoleWithoutTheServer plays part 3 of THREAT-MODEL.md: someone has the credentials of the role and connects
// without the server, so that only PostgreSQL holds. Both columns of its table are here, except the query texts,
// which TestExposureCorpus reads.
func TestRoleWithoutTheServer(t *testing.T) {
	dsn := roleDB(t, "role_psql", "--table", "app.orders")
	ctx := context.Background()
	connect := func(dsn string) *pgx.Conn {
		t.Helper()
		c, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close(ctx) })
		return c
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	admin := connect(testpg.DSN(testpg.Admin(t), strings.TrimPrefix(u.Path, "/")))
	refused := func(c *pgx.Conn, code, sql string) {
		t.Helper()
		var pe *pgconn.PgError
		if _, err := c.Exec(ctx, sql); !errors.As(err, &pe) || pe.Code != code {
			t.Errorf("%s: err = %v, want SQLSTATE %s", sql, err, code)
		}
	}
	allowed := func(c *pgx.Conn, sql string) {
		t.Helper()
		if _, err := c.Exec(ctx, sql); err != nil {
			t.Errorf("%s: %v", sql, err)
		}
	}
	query := func(c *pgx.Conn, sql string) string {
		t.Helper()
		var v string
		if err := c.QueryRow(ctx, sql).Scan(&v); err != nil {
			t.Errorf("%s: %v", sql, err)
		}
		return v
	}

	// It lifts its own defaults for good, which gives it no privilege: the refusals below come after.
	first := connect(dsn)
	allowed(first, "SET default_transaction_read_only = off")
	allowed(first, "ALTER ROLE role_psql SET default_transaction_read_only = off")
	allowed(first, "ALTER ROLE role_psql SET statement_timeout = 0")
	c := connect(dsn)
	if got := query(c, "SELECT current_setting('default_transaction_read_only') || ' ' || current_setting('statement_timeout')"); got != "off 0" {
		t.Errorf("defaults of a new session = %q, want them lifted", got)
	}

	for _, sql := range []string{
		"SELECT * FROM public.secret",
		"INSERT INTO public.secret (v) VALUES ('x')",
		"INSERT INTO app.orders (id, total) VALUES (1000, 1)",
		"UPDATE app.orders SET total = 0",
		"DELETE FROM app.orders",
		"SELECT id FROM app.orders FOR UPDATE",
		"DO $$ BEGIN LOCK TABLE app.orders IN SHARE MODE; END $$",
		"DO $$ BEGIN LOCK TABLE app.orders IN ACCESS EXCLUSIVE MODE; END $$",
		"ALTER ROLE role_psql CONNECTION LIMIT 50",
		"SET log_statement = 'none'",
		"ALTER ROLE role_psql SET log_statement = 'none'",
		"SELECT pg_read_file('/etc/passwd')",
		"COPY (SELECT 1) TO PROGRAM 'true'",
		"CREATE EXTENSION pg_trgm",
	} {
		refused(c, "42501", sql)
	}
	if query(c, "SHOW server_version_num") >= "150000" {
		refused(c, "42501", "CREATE TABLE public.mine (id int)")
	} else {
		allowed(c, "CREATE TABLE public.mine (id int)")
	}

	// It writes to the disk: a temporary table, and a large object that stays after the session.
	allowed(c, "CREATE TEMP TABLE mine AS SELECT 1 AS id")
	allowed(first, "SELECT lo_from_bytea(0, 'x')")
	_ = first.Close(ctx)
	if got := query(admin, "SELECT count(*)::text FROM pg_largeobject_metadata WHERE lomowner = 'role_psql'::regrole"); got != "1" {
		t.Errorf("large objects left by the role = %s, want 1", got)
	}

	// A transaction left open on an opened table blocks an ALTER TABLE. An advisory lock is taken from the application.
	allowed(c, "BEGIN")
	allowed(c, "SELECT count(*) FROM app.orders")
	allowed(c, "SELECT pg_advisory_xact_lock(1)")
	allowed(admin, "SET lock_timeout = '100ms'")
	refused(admin, "55P03", "ALTER TABLE app.orders ADD COLUMN note text")
	if got := query(admin, "SELECT pg_try_advisory_lock(1)::text"); got != "false" {
		t.Errorf("advisory lock held by the role: pg_try_advisory_lock = %s, want false", got)
	}
	allowed(c, "ROLLBACK")

	// The other databases of the server let PUBLIC in by default. The connections count together: c and this one,
	// then three more, and the sixth is refused.
	connect(testpg.DSN(dsn, "postgres"))
	for range 3 {
		connect(dsn)
	}
	var pe *pgconn.PgError
	if _, err := pgx.Connect(ctx, dsn); !errors.As(err, &pe) || pe.Code != "53300" {
		t.Errorf("sixth connection: err = %v, want SQLSTATE 53300", err)
	}

	// It changes its own password: whoever shares the role is locked out.
	allowed(c, "ALTER ROLE role_psql PASSWORD 'changed'")
	_ = c.Close(ctx)
	if _, err := pgx.Connect(ctx, dsn); !errors.As(err, &pe) || pe.Code != "28P01" {
		t.Errorf("former password: err = %v, want SQLSTATE 28P01", err)
	}
}

func TestRoleConnectionLimit(t *testing.T) {
	dsn := roleDB(t, "role_limit")
	adminExec(t, testpg.Admin(t), "ALTER ROLE role_limit CONNECTION LIMIT 1")
	ctx := context.Background()
	held, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close(ctx) }()
	p := start(t, dsn)
	p.initialize()
	isErr, text := p.callTool("list_schemas", nil)
	if want := "HINT: each server instance opens up to 5 connections: the CONNECTION LIMIT of role role_limit must be 5 times the number of instances that share it"; !isErr || !strings.Contains(text, "53300") || !strings.Contains(text, want) {
		t.Errorf("list_schemas = %v %q", isErr, text)
	}
}

// TestRoleWithoutSuperuser runs the script as the administrator of a managed service has it: no superuser, the
// owner of the database, CREATEROLE, and pg_read_all_stats with ADMIN OPTION. A sequence that another role owns
// can be neither granted nor given default privileges by that administrator: the script skips it with a NOTICE
// and grants the rest, where it used to stop and roll everything back. The same holds for USAGE on the schema of
// an extension that the administrator has no right on.
func TestRoleWithoutSuperuser(t *testing.T) {
	const name, mgr, owner = "role_managed", "role_mgr", "role_seq_owner"
	t.Cleanup(func() {
		adminExec(t, testpg.Admin(t), "DROP ROLE IF EXISTS "+name, "DROP ROLE "+mgr, "DROP ROLE "+owner)
	})
	adminExec(t, testpg.Admin(t),
		"CREATE ROLE "+mgr+" LOGIN CREATEROLE PASSWORD 'pgdba'",
		"GRANT pg_read_all_stats TO "+mgr+" WITH ADMIN OPTION",
		"CREATE ROLE "+owner)
	db := testpg.TempDB(t)
	adminExec(t, testpg.DSN(testpg.Admin(t), db),
		"ALTER DATABASE "+db+" OWNER TO "+mgr,
		"CREATE TABLE public.mine (id serial PRIMARY KEY)",
		"ALTER TABLE public.mine OWNER TO "+mgr,
		"CREATE SEQUENCE public.theirs",
		"ALTER SEQUENCE public.theirs OWNER TO "+owner,
		// A schema the administrator has no right on: GRANT USAGE raises 42501 there, which the script skips.
		"CREATE SCHEMA ext",
		"CREATE EXTENSION pg_stat_statements SCHEMA ext")

	out, err := exec.Command(binary, "role", "--name", name).Output()
	if err != nil {
		t.Fatalf("role: %v", err)
	}
	u, err := url.Parse(testpg.DSN(testpg.RO(t), db))
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(mgr, "pgdba")
	cfg, err := pgx.ParseConfig(u.String())
	if err != nil {
		t.Fatal(err)
	}
	var notices []string
	cfg.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) { notices = append(notices, n.Message) }
	ctx := context.Background()
	c, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(ctx) }()
	if _, err := c.Exec(ctx, string(out)); err != nil {
		t.Fatalf("script as %s: %v\nnotices: %q", mgr, err, notices)
	}

	got := strings.Join(notices, "\n")
	// A CREATEROLE administrator may set neither log_statement nor temp_file_limit: each is skipped with a WARNING,
	// like a refused grant.
	for _, want := range []string{"public.theirs", owner, "log_statement not set", "temp_file_limit not set", "USAGE on schema ext not granted: permission denied for schema ext"} {
		if !strings.Contains(got, want) {
			t.Errorf("no notice names %s: %q", want, notices)
		}
	}
	var mine, theirs bool
	if err := c.QueryRow(ctx, "SELECT has_sequence_privilege($1, 'public.mine_id_seq', 'SELECT'), "+
		"has_sequence_privilege($1, 'public.theirs', 'SELECT')", name).Scan(&mine, &theirs); err != nil {
		t.Fatal(err)
	}
	if !mine || theirs {
		t.Errorf("SELECT on mine_id_seq = %v, on theirs = %v; want true, false", mine, theirs)
	}
}

// A superuser reads every table, those created after the check too: refused even on a database without tables.
func TestRequireObserverRefusesSuperuser(t *testing.T) {
	p := start(t, "--require-observer", testpg.DSN(testpg.Admin(t), testpg.TempDB(t)))
	if code, ok := p.wait(15 * time.Second); !ok || code != 1 {
		t.Fatalf("exit code = %d, exited = %v, want 1", code, ok)
	}
	if want := "error: --require-observer: role postgres reads every table, those created later too (superuser or pg_read_all_data)"; !strings.Contains(p.stderr.String(), want) {
		t.Errorf("stderr = %q, want it to contain %q", p.stderr.String(), want)
	}
}

// Since PostgreSQL 16 a CREATEROLE administrator needs ADMIN OPTION on pg_read_all_stats to grant it: the script
// skips that grant with a WARNING and creates the role, where it used to stop and roll everything back.
func TestRoleWithoutAdminOfReadAllStats(t *testing.T) {
	const name, mgr = "role_nostats", "role_nostats_mgr"
	t.Cleanup(func() {
		adminExec(t, testpg.Admin(t), "DROP ROLE IF EXISTS "+name, "DROP ROLE "+mgr)
	})
	adminExec(t, testpg.Admin(t), "CREATE ROLE "+mgr+" LOGIN CREATEROLE PASSWORD 'pgdba'")
	db := testpg.TempDB(t)
	adminExec(t, testpg.DSN(testpg.Admin(t), db), "ALTER DATABASE "+db+" OWNER TO "+mgr)
	out, err := exec.Command(binary, "role", "--name", name).Output()
	if err != nil {
		t.Fatalf("role: %v", err)
	}
	u, err := url.Parse(testpg.DSN(testpg.RO(t), db))
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(mgr, "pgdba")
	cfg, err := pgx.ParseConfig(u.String())
	if err != nil {
		t.Fatal(err)
	}
	var notices []string
	cfg.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) { notices = append(notices, n.Severity+": "+n.Message) }
	ctx := context.Background()
	c, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(ctx) }()
	if _, err := c.Exec(ctx, string(out)); err != nil {
		t.Fatalf("script as %s: %v\nnotices: %q", mgr, err, notices)
	}
	var version int
	var member bool
	if err := c.QueryRow(ctx, "SELECT current_setting('server_version_num')::int, pg_has_role($1, 'pg_read_all_stats', 'MEMBER')", name).Scan(&version, &member); err != nil {
		t.Fatal(err)
	}
	warned := strings.Contains(strings.Join(notices, "\n"), "WARNING: pg_read_all_stats not granted")
	if version >= 160000 && (member || !warned) || version < 160000 && (!member || warned) {
		t.Errorf("version %d: member of pg_read_all_stats = %v, warnings %q", version, member, notices)
	}
}

// runRole runs the script of the role subcommand called with args, as postgres on database db, and returns the
// notices and warnings it raised.
func runRole(t *testing.T, db string, args ...string) string {
	t.Helper()
	return runRoleInput(t, db, "", args...)
}

// runRoleInput is runRole with stdin as the standard input of the role subcommand.
func runRoleInput(t *testing.T, db, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command(binary, append([]string{"role"}, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("role %v: %v", args, err)
	}
	cfg, err := pgx.ParseConfig(testpg.DSN(testpg.Admin(t), db))
	if err != nil {
		t.Fatal(err)
	}
	var notices []string
	cfg.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) { notices = append(notices, n.Severity+": "+n.Message) }
	ctx := context.Background()
	c, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(ctx) }()
	if _, err := c.Exec(ctx, string(out)); err != nil {
		t.Fatalf("script %v: %v\nnotices: %q", args, err, notices)
	}
	return strings.Join(notices, "\n")
}

// roleState returns, for each name, its attributes and settings, then the grants of the script that it holds.
func roleState(t *testing.T, db string, names ...string) map[string]string {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.Connect(ctx, testpg.DSN(testpg.Admin(t), db))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(ctx) }()
	got := map[string]string{}
	for _, n := range names {
		var s string
		err := c.QueryRow(ctx, `SELECT format('login=%s limit=%s settings=%s | connect=%s stats=%s seq=%s orders=%s',
		    r.rolcanlogin, r.rolconnlimit,
		    (SELECT array_agg(x ORDER BY x) FROM pg_db_role_setting s, unnest(s.setconfig) x WHERE s.setrole = r.oid),
		    has_database_privilege(r.oid, current_database(), 'CONNECT'), pg_has_role(r.oid, 'pg_read_all_stats', 'MEMBER'),
		    has_sequence_privilege(r.oid, 'app.orders_id_seq', 'SELECT'),
		    has_table_privilege(r.oid, 'app.orders', 'SELECT'))
		  FROM pg_roles r WHERE r.rolname = $1`, n).Scan(&s)
		if err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		got[n] = s
	}
	return got
}

// rerunDB creates a database with a table app.orders fed by a sequence, and drops names when the test ends.
func rerunDB(t *testing.T, names ...string) string {
	t.Helper()
	t.Cleanup(func() {
		for _, n := range names {
			adminExec(t, testpg.Admin(t), "DROP ROLE IF EXISTS "+n)
		}
	})
	db := testpg.TempDB(t)
	adminExec(t, testpg.DSN(testpg.Admin(t), db),
		"CREATE SCHEMA app", "CREATE TABLE app.orders (id bigserial PRIMARY KEY, total int)")
	return db
}

const (
	created = "login=t limit=5 settings={default_transaction_read_only=on,log_statement=all,statement_timeout=30s,temp_file_limit=1GB} | connect=t stats=t seq=t"
	// The pre-existing role of the tests below: other attributes, one setting of its own, no log_statement and no temp_file_limit.
	preexisting = "login=f limit=2 settings={statement_timeout=7s} | connect=t stats=t seq=t"
)

// The script runs again on the roles it created, and applies its grants again.
func TestRoleScriptRunsTwice(t *testing.T) {
	db := rerunDB(t, "role_twice")
	if got := runRole(t, db, "--name", "role_twice"); strings.Contains(got, "already exists") {
		t.Errorf("first run: %q", got)
	}
	got := runRole(t, db, "--name", "role_twice")
	if want := "NOTICE: role role_twice already exists: its attributes and settings are left untouched and it keeps the rights it has; only the grants of this script are applied"; !strings.Contains(got, want) {
		t.Errorf("second run: notices %q, want %q", got, want)
	}
	if s := roleState(t, db, "role_twice")["role_twice"]; s != created+" orders=f" {
		t.Errorf("role_twice: %s", s)
	}
}

// A table is opened later to a role that exists, without touching its attributes or settings.
func TestRoleOpensATableToAnExistingRole(t *testing.T) {
	db := rerunDB(t, "role_later")
	adminExec(t, testpg.Admin(t), "CREATE ROLE role_later NOLOGIN CONNECTION LIMIT 2", "ALTER ROLE role_later SET statement_timeout = '7s'")
	runRole(t, db, "--name", "role_later", "--table", "app.orders")
	if s := roleState(t, db, "role_later")["role_later"]; s != preexisting+" orders=t" {
		t.Errorf("role_later: %s", s)
	}
}

// The batch of the roadmap: the name in the middle exists. All three end up with the grants, the two new ones are
// created, and the existing one keeps its attributes and settings.
func TestRoleBatchWithAnExistingRole(t *testing.T) {
	names := []string{"role_b1", "role_b2", "role_b3"}
	db := rerunDB(t, names...)
	adminExec(t, testpg.Admin(t), "CREATE ROLE role_b2 NOLOGIN CONNECTION LIMIT 2", "ALTER ROLE role_b2 SET statement_timeout = '7s'")
	got := runRole(t, db, "--name", "role_b1", "--name", "role_b2", "--name", "role_b3")
	if strings.Count(got, "already exists") != 1 || !strings.Contains(got, "role role_b2 already exists") {
		t.Errorf("notices %q", got)
	}
	state := roleState(t, db, names...)
	for n, want := range map[string]string{"role_b1": created, "role_b2": preexisting, "role_b3": created} {
		if state[n] != want+" orders=f" {
			t.Errorf("%s: %s, want %s orders=f", n, state[n], want)
		}
	}
}

// scramVerifier computes the SCRAM-SHA-256 verifier of password, as RFC 7677 and PostgreSQL define it, with a fixed
// salt: the test needs a valid verifier, not a secret one.
func scramVerifier(t *testing.T, password string) string {
	t.Helper()
	salt := []byte("0123456789abcdef")
	salted, err := pbkdf2.Key(sha256.New, password, salt, 4096, sha256.Size)
	if err != nil {
		t.Fatal(err)
	}
	mac := func(msg string) []byte { m := hmac.New(sha256.New, salted); m.Write([]byte(msg)); return m.Sum(nil) }
	stored := sha256.Sum256(mac("Client Key"))
	b64 := base64.StdEncoding.EncodeToString
	return "SCRAM-SHA-256$4096:" + b64(salt) + "$" + b64(stored[:]) + ":" + b64(mac("Server Key"))
}

// login connects to db as role with password and returns the error.
func login(t *testing.T, db, role, password string) error {
	t.Helper()
	u, err := url.Parse(testpg.DSN(testpg.RO(t), db))
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(role, password)
	ctx := context.Background()
	c, err := pgx.Connect(ctx, u.String())
	if err == nil {
		_ = c.Close(ctx)
	}
	return err
}

// The lines that people send: a role that does not exist is created with the verifier as its password, and the
// password then logs in. A role that exists keeps its password, and the NOTICE says so without repeating the verifier sent for it.
func TestRoleFromVerifiers(t *testing.T) {
	db := rerunDB(t, "role_from_new", "role_from_old")
	adminExec(t, testpg.Admin(t), "CREATE ROLE role_from_old LOGIN PASSWORD 'old password'")
	newV, oldV := scramVerifier(t, "new one"), scramVerifier(t, "taken over")
	got := runRoleInput(t, db, "role_from_new "+newV+"\nrole_from_old\t"+oldV+"\r\n", "--from", "-", "--table", "app.orders")

	want := "NOTICE: role role_from_old already exists: its attributes and settings are left untouched and it keeps the rights it has; " +
		"only the grants of this script are applied. Its password was not changed"
	if strings.Count(got, "already exists") != 1 || !strings.Contains(got, want) || strings.Contains(got, oldV) {
		t.Errorf("notices %q, want %q", got, want)
	}
	if s := roleState(t, db, "role_from_new")["role_from_new"]; s != created+" orders=t" {
		t.Errorf("role_from_new: %s", s)
	}
	if err := login(t, db, "role_from_new", "new one"); err != nil {
		t.Errorf("login with the password of the verifier: %v", err)
	}
	if err := login(t, db, "role_from_old", "old password"); err != nil {
		t.Errorf("existing role, its own password: %v", err)
	}
	var pgErr *pgconn.PgError
	if err := login(t, db, "role_from_old", "taken over"); !errors.As(err, &pgErr) || pgErr.Code != "28P01" {
		t.Errorf("existing role, the password of the line: %v, want SQLSTATE 28P01", err)
	}
}
