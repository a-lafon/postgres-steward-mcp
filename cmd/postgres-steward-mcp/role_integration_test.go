//go:build integration

package main

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testpg"
)

// database creates a database, runs stmts in it as postgres and returns the DSN of postgres for it. roles, separated
// by commas, are dropped when the test ends, after the database, which holds what they own.
func database(t *testing.T, roles string, stmts ...string) string {
	t.Helper()
	c := testpg.Conn(t, testpg.Admin(t))
	t.Cleanup(func() { testpg.Exec(t, c, "DROP ROLE IF EXISTS "+roles) })
	return testpg.As(testpg.Fresh(t, stmts...), "postgres")
}

// shop creates two tables, one in a schema of its own, both fed by a sequence, and revokes CONNECT from PUBLIC.
var shop = []string{
	"DO $$ BEGIN EXECUTE format('REVOKE CONNECT ON DATABASE %I FROM PUBLIC', current_database()); END $$",
	"CREATE EXTENSION pg_stat_statements",
	"CREATE TABLE public.secret (id serial PRIMARY KEY, v text)",
	"INSERT INTO public.secret (v) VALUES ('s1'), ('s2')",
	"CREATE SCHEMA app",
	"CREATE TABLE app.orders (id bigserial PRIMARY KEY, total int)",
	"INSERT INTO app.orders (total) SELECT g FROM generate_series(1, 100) g",
	"ANALYZE",
}

// login returns dsn for role with another password than the one of the fixture.
func login(dsn, role, password string) string {
	return strings.Replace(testpg.As(dsn, role), ":pgdba@", ":"+password+"@", 1)
}

// runScript runs on dsn the script that the role subcommand prints for args and stdin, and returns the notices it
// raises.
func runScript(t *testing.T, dsn, stdin string, args ...string) string {
	t.Helper()
	cmd := command(t, append([]string{"role"}, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	script, err := cmd.Output()
	test.NoErr(t, err)
	cfg, err := pgx.ParseConfig(dsn)
	test.NoErr(t, err)
	notices := ""
	cfg.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) { notices += n.Severity + ": " + n.Message + "\n" }
	c, err := pgx.ConnectConfig(context.Background(), cfg)
	test.NoErr(t, err)
	defer func() { _ = c.Close(context.Background()) }()
	testpg.Exec(t, c, string(script))
	return notices
}

// roleDSN creates a database, then the role name with the script of the role subcommand for args, and returns the DSN of
// that role.
func roleDSN(t *testing.T, name string, args ...string) string {
	t.Helper()
	dsn := database(t, name, shop...)
	runScript(t, dsn, "", append([]string{"--name", name}, args...)...)
	testpg.Exec(t, testpg.Conn(t, dsn), "ALTER ROLE "+name+" PASSWORD 'pgdba'")
	return testpg.As(dsn, name)
}

func TestRoleObserver(t *testing.T) {
	dsn := roleDSN(t, "role_observer")
	p := start(t, "--require-observer", dsn)

	const sent = "The rows of that table will then be sent to the model provider with the tool results."
	test.Equal(t, p.Fails(t, "execute_sql", `{"sql": "SELECT * FROM public.secret"}`), "ERROR: permission denied for table secret (SQLSTATE 42501)\n"+
		`HINT: role role_observer may not read secret. A DBA can open the whole table with GRANT SELECT ON "secret" TO "role_observer" `+
		"(schema-qualified, with USAGE on its schema; postgres-steward-mcp role --table prints both). "+sent)
	// Outside public, PostgreSQL refuses the schema before the table: the hint names the schema.
	test.Equal(t, p.Fails(t, "explain_query", `{"sql": "SELECT * FROM app.orders"}`), "ERROR: permission denied for schema app (SQLSTATE 42501)\n"+
		"HINT: role role_observer may not use schema app. A DBA can open one of its tables with postgres-steward-mcp role --table app.<table>, "+
		`which grants USAGE ON SCHEMA "app" and SELECT on that table. `+sent+"\nPOSITION: 15")
	// What the observer level keeps: the schema, the sequences (through their own grant), the health checks.
	test.Match(t, p.OK(t, "get_object_details", `{"schema_name": "app", "object_name": "orders", "object_type": "table"}`), `\Atable app\.orders:`)
	test.Contains(t, p.OK(t, "list_objects", `{"schema_name": "app", "object_type": "sequence"}`), "\norders_id_seq,bigint,100,")
	test.Lacks(t, p.OK(t, "analyze_db_health", `{"health_type": "sequence,connection"}`), "not checked", "hidden")
	test.Lacks(t, p.OK(t, "get_top_queries", `{"limit": 1}`), "hidden")
	p.logs(t, "role role_observer: reads 0 of 2 tables and views\n")
	test.Lacks(t, p.stop(t), "WARNING")

	// The limit of the temporary files holds in a tool call. Lowered here, so that the test does not write 1 GB.
	testpg.Exec(t, testpg.Conn(t, testpg.Admin(t)), "ALTER ROLE role_observer SET temp_file_limit = '1MB'")
	sorted := start(t, dsn).Fails(t, "execute_sql", `{"sql": "SELECT g FROM generate_series(1, 1000000) AS g ORDER BY g DESC"}`)
	test.Contains(t, sorted, "SQLSTATE 53400")
}

func TestRoleOpenTable(t *testing.T) {
	dsn := roleDSN(t, "role_open", "--table", "app.orders")
	p := start(t, dsn)
	test.Match(t, p.OK(t, "execute_sql", `{"sql": "SELECT count(*) FROM app.orders"}`), `\Acount\n100\n`)
	p.OK(t, "explain_query", `{"sql": "SELECT * FROM app.orders WHERE total = 1"}`)
	test.Contains(t, p.Fails(t, "execute_sql", `{"sql": "SELECT * FROM public.secret"}`), "SQLSTATE 42501")
	p.logs(t, "role role_open: reads 1 of 2 tables and views: app.orders\n")

	refused := finish(t, "--require-observer", dsn)
	test.Equal(t, refused.code, 1)
	test.Contains(t, refused.stderr, "error: --require-observer: role role_open: reads 1 of 2 tables and views: app.orders; "+
		"the observer level reads none (postgres-steward-mcp role --help)\n")
	// The audit that the connection of the check starts may log its own line before the process exits, but no failure:
	// the refusal closed its pool.
	test.Lacks(t, refused.stderr, "role audit failed")
}

// On a database where PUBLIC has no USAGE on schema public, which holds pg_stat_statements and hypopg, the script gives
// the role USAGE on that schema, so that get_top_queries and the hypothetical indexes still work.
func TestRoleExtensionSchemaWithoutPublicUsage(t *testing.T) {
	dsn := database(t, "role_extschema", append(shop, "CREATE EXTENSION hypopg", "REVOKE USAGE ON SCHEMA public FROM PUBLIC")...)
	runScript(t, dsn, "", "--name", "role_extschema", "--table", "app.orders")
	testpg.Exec(t, testpg.Conn(t, dsn), "ALTER ROLE role_extschema PASSWORD 'pgdba'")
	p := start(t, testpg.As(dsn, "role_extschema"))
	p.OK(t, "get_top_queries", `{"limit": 1}`)
	p.OK(t, "explain_query", `{"sql": "SELECT * FROM app.orders WHERE total = 1",
		"hypothetical_indexes": [{"table": "app.orders", "columns": ["total"]}]}`)
}

// The flag checks before serving: a database it cannot reach is a refusal too, not a start. So is a superuser, which
// reads every table, those created after the check too, even on a database without tables.
func TestRequireObserverRefuses(t *testing.T) {
	for dsn, want := range map[string]string{
		unreachable: "cannot check the role: cannot connect to the database:",
		testpg.DSN(testpg.Admin(t), testpg.TempDB(t)): "role postgres reads every table, those created later too (superuser or pg_read_all_data)",
	} {
		refused := finish(t, "--require-observer", dsn)
		test.Equal(t, refused.code, 1, want)
		test.Contains(t, refused.stderr, "error: --require-observer: "+want)
	}
}

// TestRoleWithoutTheServer plays part 3 of THREAT-MODEL.md: someone has the credentials of the role and connects
// without the server, so that only PostgreSQL holds. Both columns of its table are here, except the query texts,
// which TestExposureCorpus reads.
func TestRoleWithoutTheServer(t *testing.T) {
	dsn := roleDSN(t, "role_psql", "--table", "app.orders")
	ctx := context.Background()
	admin := testpg.Conn(t, testpg.As(dsn, "postgres"))
	refused := func(c *pgx.Conn, code string, stmts ...string) {
		t.Helper()
		for _, sql := range stmts {
			_, err := c.Exec(ctx, sql)
			test.Equal(t, testpg.SQLState(err), code, sql)
		}
	}
	const settings = `SELECT concat_ws(' ', current_setting('default_transaction_read_only'), current_setting('statement_timeout'),
		current_setting('log_statement'), current_setting('temp_file_limit'))`

	// It lifts its own defaults for good, which gives it no privilege: the refusals below come after.
	first := testpg.Conn(t, dsn)
	test.Equal(t, testpg.Get[string](t, first, settings), "on 30s all 1GB")
	testpg.Exec(t, first,
		"SET default_transaction_read_only = off",
		"ALTER ROLE role_psql SET default_transaction_read_only = off",
		"ALTER ROLE role_psql SET statement_timeout = 0")
	c := testpg.Conn(t, dsn)
	test.Equal(t, testpg.Get[string](t, c, settings), "off 0 all 1GB")

	refused(c, "42501",
		"SELECT * FROM public.secret",
		"INSERT INTO public.secret (v) VALUES ('x')",
		"INSERT INTO app.orders (id, total) VALUES (1000, 1)",
		"UPDATE app.orders SET total = 0",
		"DELETE FROM app.orders",
		"SELECT id FROM app.orders FOR UPDATE",
		"DO $$ BEGIN LOCK TABLE app.orders IN SHARE MODE; END $$",
		"DO $$ BEGIN LOCK TABLE app.orders IN ACCESS EXCLUSIVE MODE; END $$",
		"SELECT nextval('app.orders_id_seq')",
		"CREATE TABLE app.mine (id int)",
		"ALTER ROLE role_psql CONNECTION LIMIT 50",
		// The log of its statements and the limit of its temporary files: unlike its defaults, it cannot lift them.
		"SET log_statement = 'none'",
		"SELECT set_config('log_statement', 'none', true)",
		"ALTER ROLE role_psql SET log_statement = 'none'",
		"SET temp_file_limit = -1",
		"SELECT set_config('temp_file_limit', '-1', true)",
		"ALTER ROLE role_psql SET temp_file_limit = -1",
		"SELECT pg_read_file('/etc/passwd')",
		"COPY (SELECT 1) TO PROGRAM 'true'",
		"CREATE EXTENSION pg_trgm",
	)
	if testpg.Get[int](t, c, "SELECT current_setting('server_version_num')::int") >= 150000 {
		refused(c, "42501", "CREATE TABLE public.mine (id int)")
	} else {
		testpg.Exec(t, c, "CREATE TABLE public.mine (id int)")
	}

	// It writes to the disk: a temporary table, and a large object that stays after the session.
	testpg.Exec(t, c, "CREATE TEMP TABLE mine AS SELECT 1 AS id")
	testpg.Exec(t, first, "SELECT lo_from_bytea(0, 'x')")
	test.NoErr(t, first.Close(ctx))
	test.Equal(t, testpg.Get[int](t, admin, "SELECT count(*) FROM pg_largeobject_metadata WHERE lomowner = 'role_psql'::regrole"), 1)

	// A transaction left open on an opened table blocks an ALTER TABLE. An advisory lock is taken from the application.
	testpg.Exec(t, c, "BEGIN", "SELECT count(*) FROM app.orders", "SELECT pg_advisory_xact_lock(1)")
	testpg.Exec(t, admin, "SET lock_timeout = '100ms'")
	refused(admin, "55P03", "ALTER TABLE app.orders ADD COLUMN note text")
	test.Equal(t, testpg.Get[bool](t, admin, "SELECT pg_try_advisory_lock(1)"), false, "lock 1 taken by the application")
	testpg.Exec(t, c, "ROLLBACK")

	// The other databases of the server let PUBLIC in by default. The connections count together: c and this one,
	// then three more, and the sixth is refused.
	testpg.Conn(t, testpg.DSN(dsn, "postgres"))
	for range 3 {
		testpg.Conn(t, dsn)
	}
	_, err := pgx.Connect(ctx, dsn)
	test.Equal(t, testpg.SQLState(err), "53300", "sixth connection")

	// It changes its own password: whoever shares the role is locked out.
	testpg.Exec(t, c, "ALTER ROLE role_psql PASSWORD 'changed'")
	test.NoErr(t, c.Close(ctx))
	_, err = pgx.Connect(ctx, dsn)
	test.Equal(t, testpg.SQLState(err), "28P01", "former password")
}

func TestRoleConnectionLimit(t *testing.T) {
	dsn := roleDSN(t, "role_limit")
	testpg.Exec(t, testpg.Conn(t, testpg.Admin(t)), "ALTER ROLE role_limit CONNECTION LIMIT 1")
	testpg.Conn(t, dsn) // holds the only connection
	test.Contains(t, start(t, dsn).Fails(t, "list_schemas", nil), "SQLSTATE 53300", "HINT: each server instance opens up to 5 connections: "+
		"the CONNECTION LIMIT of role role_limit must be 5 times the number of instances that share it")
}

// roleState reads the attributes and the settings of role $1, then the grants of the script that it holds.
const roleState = `SELECT format('login=%s limit=%s settings=%s connect=%s stats=%s sequences=%s,%s orders=%s', r.rolcanlogin, r.rolconnlimit,
	(SELECT array_agg(x ORDER BY x) FROM pg_db_role_setting s, unnest(s.setconfig) x WHERE s.setrole = r.oid),
	has_database_privilege(r.oid, current_database(), 'CONNECT'), pg_has_role(r.oid, 'pg_read_all_stats', 'MEMBER'),
	has_sequence_privilege(r.oid, 'public.secret_id_seq', 'SELECT'), has_sequence_privilege(r.oid, 'app.orders_id_seq', 'SELECT'),
	has_table_privilege(r.oid, 'app.orders', 'SELECT')) FROM pg_roles r WHERE r.rolname = $1`

// What the script gives to a role it creates, as roleState writes it.
const (
	attributes = "login=t limit=5 settings={default_transaction_read_only=on,log_statement=all,statement_timeout=30s,temp_file_limit=1GB} "
	grants     = "connect=t stats=t sequences=t,t "
)

// The script as the administrator of a managed service runs it: no superuser, the owner of the database, CREATEROLE.
// What that administrator may not grant or set is skipped with a NOTICE or a WARNING, and the rest is done, where the
// script used to stop and roll everything back.
func TestRoleWithoutSuperuser(t *testing.T) {
	dsn := database(t, "role_nostats, role_managed, role_mgr, role_owner", shop...)
	admin := testpg.Conn(t, dsn)
	testpg.Exec(t, admin,
		"CREATE ROLE role_mgr LOGIN CREATEROLE PASSWORD 'pgdba'",
		"CREATE ROLE role_owner",
		"ALTER DATABASE "+admin.Config().Database+" OWNER TO role_mgr",
		"ALTER SCHEMA app OWNER TO role_mgr",
		"ALTER TABLE app.orders OWNER TO role_mgr",      // its sequence follows
		"ALTER TABLE public.secret OWNER TO role_owner", // and so does this one, on which role_mgr has no right
		"CREATE SCHEMA ext",                             // nor on this schema
		"ALTER EXTENSION pg_stat_statements SET SCHEMA ext")

	// Since PostgreSQL 16, granting pg_read_all_stats takes ADMIN OPTION on it.
	notices := runScript(t, testpg.As(dsn, "role_mgr"), "", "--name", "role_nostats")
	may := testpg.Get[int](t, admin, "SELECT current_setting('server_version_num')::int") < 160000
	test.Equal(t, testpg.Get[bool](t, admin, "SELECT pg_has_role('role_nostats', 'pg_read_all_stats', 'MEMBER')"), may)
	test.Equal(t, strings.Contains(notices, "WARNING: pg_read_all_stats not granted"), !may, notices)

	testpg.Exec(t, admin, "GRANT pg_read_all_stats TO role_mgr WITH ADMIN OPTION")
	notices = runScript(t, testpg.As(dsn, "role_mgr"), "", "--name", "role_managed")
	test.Contains(t, notices, "WARNING: log_statement not set", "WARNING: temp_file_limit not set",
		"WARNING: USAGE on schema ext not granted: permission denied for schema ext",
		"NOTICE: sequence public.secret_id_seq left unchecked", "NOTICE: sequences that role_owner creates later left unchecked")
	test.Equal(t, testpg.Get[string](t, admin, roleState, "role_managed"),
		"login=t limit=5 settings={default_transaction_read_only=on,statement_timeout=30s} connect=t stats=t sequences=f,t orders=f")
}

// The script runs again. It creates the roles that do not exist. A role that exists, created by the script or not, keeps
// its attributes and its settings, and receives the grants: a table is opened to it later.
func TestRoleScriptOnExistingRoles(t *testing.T) {
	dsn := database(t, "role_new1, role_old, role_new2", shop...)
	admin := testpg.Conn(t, dsn)
	testpg.Exec(t, admin, "CREATE ROLE role_old NOLOGIN CONNECTION LIMIT 2", "ALTER ROLE role_old SET statement_timeout = '7s'")
	const (
		old    = "login=f limit=2 settings={statement_timeout=7s} "
		exists = " already exists: its attributes and settings are left untouched and it keeps the rights it has; " +
			"only the grants of this script are applied\n"
	)
	states := func(want ...string) {
		t.Helper()
		for i, name := range []string{"role_new1", "role_old", "role_new2"} {
			test.Equal(t, testpg.Get[string](t, admin, roleState, name), want[i], name)
		}
	}
	notices := runScript(t, dsn, "", "--name", "role_new1", "--name", "role_old", "--name", "role_new2")
	test.Equal(t, notices, "NOTICE: role role_old"+exists)
	states(attributes+grants+"orders=f", old+grants+"orders=f", attributes+grants+"orders=f")

	notices = runScript(t, dsn, "", "--name", "role_new1", "--name", "role_old", "--table", "app.orders")
	test.Contains(t, notices, "NOTICE: role role_new1"+exists, "NOTICE: role role_old"+exists)
	states(attributes+grants+"orders=t", old+grants+"orders=t", attributes+grants+"orders=f")
}

// The lines that people send: a role that does not exist is created with the verifier as its password, and the
// password then logs in. A role that exists keeps its password, and the NOTICE says so without repeating the verifier
// sent for it.
func TestRoleFromVerifiers(t *testing.T) {
	dsn := database(t, "role_from_new, role_from_old", shop...)
	admin := testpg.Conn(t, dsn)
	testpg.Exec(t, admin, "CREATE ROLE role_from_old LOGIN PASSWORD 'taken over'")
	const verifier = "SELECT rolpassword FROM pg_authid WHERE rolname = 'role_from_old'"
	takenOver := testpg.Get[string](t, admin, verifier)
	testpg.Exec(t, admin, "ALTER ROLE role_from_old PASSWORD 'pgdba'")
	lines := "role_from_new\t" + testpg.Get[string](t, admin, verifier) + "\r\nrole_from_old " + takenOver + "\n"

	test.Equal(t, runScript(t, dsn, lines, "--from", "-", "--table", "app.orders"), "NOTICE: role role_from_old already exists: "+
		"its attributes and settings are left untouched and it keeps the rights it has; only the grants of this script are applied. "+
		"Its password was not changed\n")
	test.Equal(t, testpg.Get[string](t, admin, roleState, "role_from_new"), attributes+grants+"orders=t")
	test.Equal(t, testpg.Get[string](t, admin, roleState, "role_from_old"), "login=t limit=-1 settings= "+grants+"orders=t")
	testpg.Conn(t, testpg.As(dsn, "role_from_new"))
	testpg.Conn(t, testpg.As(dsn, "role_from_old"))
}
