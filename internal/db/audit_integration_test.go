//go:build integration

package db

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testpg"
)

// waitAudit waits until logs has the lines of a role audit, which are written at once.
func waitAudit(t *testing.T, logs *test.Buffer) {
	t.Helper()
	test.Eventually(t, "the role audit", func() bool { return strings.Contains(logs.String(), " tables and views") })
}

// audit returns what the server logs of the role of dsn over several calls, then what setup and --require-observer ask:
// whether the role may write, and whether it reads every table.
func audit(t *testing.T, dsn string) string {
	t.Helper()
	logs := test.Log(t)
	d := open(t, dsn)
	var a Access
	var writes bool
	test.NoErr(t, d.ReadOnly(context.Background(), func(ctx context.Context, tx pgx.Tx) (err error) {
		a, err = ReadAccess(ctx, tx)
		test.NoErr(t, err)
		_, writes, err = AuditRole(ctx, tx)
		return err
	}))
	waitAudit(t, logs)
	read[int](t, d, "SELECT 1") // it starts no second audit
	return fmt.Sprintf("%swrites %t, reads all %t", logs, writes, a.ReadsAll)
}

// cron is the tables of an extension that every role may read, as pg_cron's cron.job, in a schema that no role may use.
var cron = []string{
	"CREATE EXTENSION pg_stat_statements", "CREATE SCHEMA cron", "CREATE TABLE cron.job (command text)", "CREATE TABLE cron.run (command text)",
	"ALTER TABLE cron.run ENABLE ROW LEVEL SECURITY", "GRANT SELECT ON cron.job, cron.run TO PUBLIC",
	"ALTER EXTENSION pg_stat_statements ADD TABLE cron.job", "ALTER EXTENSION pg_stat_statements ADD TABLE cron.run",
	"INSERT INTO cron.job SELECT 'VACUUM secret_' || i % 3 FROM generate_series(1, 100) i", "INSERT INTO cron.run SELECT * FROM cron.job", "ANALYZE cron.job, cron.run",
}

// The audit logs what the role reads, then warns about each right that reaches further than a grant to read. The names
// of the tables say how audit_it holds the right: by its own grant, through a group, through a role that it reaches by
// SET ROLE only, or as everyone does.
func TestRoleAudit(t *testing.T) {
	for _, name := range []string{"audit_it", "audit_group", "audit_mid", "audit_set"} {
		testpg.Role(t, testpg.RO(t), name)
	}
	a := testpg.Conn(t, testpg.Admin(t))
	// audit_it inherits from audit_mid, which inherits nothing from audit_set.
	testpg.Exec(t, a, "ALTER ROLE audit_mid NOINHERIT", "GRANT audit_set TO audit_mid", "GRANT audit_group, audit_mid, pg_read_all_stats TO audit_it")
	const (
		warning = "WARNING: role audit_it: "
		refused = "; restricted mode refuses writes, but only a role with SELECT only holds for every client\n"
	)
	var builtin []string
	var builtinLog string
	version := testpg.Get[int](t, a, "SELECT current_setting('server_version_num')::int / 10000")
	for _, g := range []struct {
		since      int
		role, text string
	}{ // by name, the order of the warnings
		{15, "pg_checkpoint", "can run CHECKPOINT"},
		{16, "pg_create_subscription", "can create subscriptions"},
		{17, "pg_maintain", "can run VACUUM, CLUSTER, REINDEX and LOCK TABLE on every table"},
		{14, "pg_read_all_data", "reads every table"},
		{14, "pg_write_all_data", "writes to every table, those created later too"},
	} {
		if version >= g.since {
			builtin = append(builtin, "GRANT "+g.role+" TO audit_it")
			builtinLog += fmt.Sprintf("%s%s (%s)\n", warning, g.text, g.role)
		}
	}

	for _, tt := range []struct {
		name, role string
		setup      []string
		want       string
	}{
		{"only grants to read", "audit_it", []string{
			"CREATE EXTENSION pg_stat_statements", // its views are granted to PUBLIC: no user table
			"CREATE TABLE closed (id int)", "CREATE VIEW v AS SELECT id FROM closed", "CREATE TABLE by_group (id int)", "GRANT SELECT ON by_group, v TO audit_group",
		}, "role audit_it: reads 2 of 3 tables and views: public.by_group, public.v\nwrites false, reads all false"},
		// pg_stats shows the values of a table without USAGE on its schema, and an extension may own the table. The tables
		// of cron are left out of the count, and pg_stats shows the values of job: run has row-level security.
		{"every way to read", "audit_it", append(cron,
			"CREATE SCHEMA hidden", "CREATE TABLE hidden.t (id int)", "GRANT SELECT ON hidden.t TO audit_it",
			"CREATE TABLE by_ext (id int)", "ALTER EXTENSION pg_stat_statements ADD TABLE by_ext", "GRANT SELECT ON by_ext TO audit_it",
			"CREATE TABLE by_set (id int)", "GRANT SELECT ON by_set TO audit_set",
			"CREATE TABLE by_public (id int, secret text)", "GRANT SELECT (id) ON by_public TO PUBLIC",
			"CREATE TABLE closed (id int)",
			"CREATE FUNCTION peek() RETURNS bigint LANGUAGE sql SECURITY DEFINER AS 'SELECT count(*) FROM closed'",
		), "role audit_it: reads 4 of 5 tables and views: hidden.t, public.by_ext, public.by_public, public.by_set\n" +
			warning + "pg_stats shows it the column statistics, samples of values included, of 1 extension table(s) that PUBLIC or pg_monitor may read, " +
			"which the count above and --require-observer leave out: cron.job\n" +
			warning + "1 table(s) or view(s) readable by every role through a grant to PUBLIC: public.by_public\n" +
			warning + "can execute 1 SECURITY DEFINER function(s), which run with their owner's rights (PostgreSQL grants EXECUTE to PUBLIC by default): public.peek\n" +
			"writes false, reads all false"},
		{"a write that everyone has", "audit_it", []string{
			"CREATE TABLE by_public (id int)", "GRANT DELETE ON by_public TO PUBLIC",
		}, "role audit_it: reads 0 of 1 tables and views\n" +
			warning + "can write to 1 table(s) or view(s) through a grant to PUBLIC, which every role holds: public.by_public" + refused + "writes true, reads all false"},
		// A table is written only through a role that may use its schema: audit_set, for half.
		{"every way to write", "audit_it", []string{
			"CREATE TABLE by_column (id int, note text)", "GRANT UPDATE (note) ON by_column TO audit_it",
			"CREATE TABLE by_group (id int)", "GRANT INSERT ON by_group TO audit_group",
			"CREATE TABLE by_set (id int)", "GRANT TRUNCATE ON by_set TO audit_set",
			"CREATE TABLE by_public (id int)", "GRANT DELETE ON by_public TO PUBLIC",
			"CREATE SCHEMA shut", "CREATE TABLE shut.by_public (id int)", "GRANT DELETE ON shut.by_public TO PUBLIC",
			"CREATE TABLE shut.own (id int)", "GRANT DELETE ON shut.own TO audit_it",
			"CREATE SCHEMA half", "GRANT USAGE ON SCHEMA half TO audit_set",
			"CREATE TABLE half.by_public (id int)", "GRANT DELETE ON half.by_public TO PUBLIC",
			"CREATE TABLE half.by_set (id int)", "GRANT TRUNCATE ON half.by_set TO audit_set",
			"CREATE TABLE half.own (id int)", "GRANT DELETE ON half.own TO audit_it",
		}, "role audit_it: reads 0 of 9 tables and views\n" +
			warning + "can write to 4 table(s) or view(s), with its own rights or those of a role it is a member of: " +
			"half.by_set, public.by_column, public.by_group, public.by_set" + refused +
			warning + "can write to 2 table(s) or view(s) through a grant to PUBLIC, which every role holds: half.by_public, public.by_public" + refused +
			"writes true, reads all false"},
		{"superuser", "postgres", []string{
			"DO $$ BEGIN FOR i IN 1..6 LOOP EXECUTE 'CREATE TABLE t' || i || ' (id int)'; END LOOP; END $$",
		}, "role postgres: reads 6 of 6 tables and views: public.t1, public.t2, public.t3, public.t4, public.t5, …\n" +
			"WARNING: role postgres: is a superuser; use a dedicated read-only role\nWARNING: role postgres: bypasses row-level security\n" +
			"WARNING: role postgres: owns tables; prefer a role with SELECT only\n" +
			"WARNING: role postgres: can write to 6 table(s) or view(s), with its own rights or those of a role it is a member of: " +
			"public.t1, public.t2, public.t3, public.t4, public.t5, …" + refused +
			"writes true, reads all true"},
		// On a database that has no table yet, no count shows them.
		{"built-in roles", "audit_it", builtin, "role audit_it: reads 0 of 0 tables and views\n" + builtinLog + "writes true, reads all true"},
		{"built-in roles and a table", "audit_it", append(builtin, "CREATE TABLE t (id int)"), "role audit_it: reads 1 of 1 tables and views: public.t\n" + builtinLog +
			warning + "can write to 1 table(s) or view(s), with its own rights or those of a role it is a member of: public.t" + refused + "writes true, reads all true"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			test.Equal(t, audit(t, testpg.As(testpg.Fresh(t, tt.setup...), tt.role)), tt.want)
		})
	}

	// What the warning about cron.job says, seen by the role itself.
	d := open(t, noAudit, testpg.As(testpg.Fresh(t, cron...), "audit_it"))
	test.Equal(t, read[string](t, d, "SELECT string_agg(tablename, ', ') FROM pg_stats WHERE most_common_vals::text LIKE '%VACUUM secret_%'"), "job")
}

func TestUnrestrictedModeRunsNoAudit(t *testing.T) {
	logs := test.Log(t)
	d := open(t, noAudit, testpg.Admin(t))
	read[int](t, d, "SELECT 1")
	test.Equal(t, d.audited.Load(), false)
	test.Equal(t, logs.String(), "")
}

// A failed audit logs its error once and leaves the next call to run it again. The role may open one connection: the
// audit fails as long as a call holds it.
func TestRoleAuditRunsAgainAfterFailure(t *testing.T) {
	dsn := testpg.Role(t, testpg.RO(t), "audit_it")
	a := testpg.Conn(t, testpg.Admin(t))
	testpg.Exec(t, a, "ALTER ROLE audit_it CONNECTION LIMIT 1")
	logs := test.Log(t)
	d := open(t, dsn)
	test.NoErr(t, d.ReadOnly(context.Background(), func(context.Context, pgx.Tx) error {
		for range 2 {
			d.startAudit()
			test.Eventually(t, "the audit to fail", func() bool { return !d.audited.Load() })
		}
		return nil
	}))
	test.Match(t, logs.String(), `\AWARNING: role audit failed: cannot connect to the database: `, `too many connections for role "audit_it" \(SQLSTATE 53300\)\n\z`)
	test.Equal(t, strings.Count(logs.String(), "role audit failed"), 1, "failures logged")

	testpg.Exec(t, a, "ALTER ROLE audit_it CONNECTION LIMIT -1")
	read[int](t, d, "SELECT 1")
	waitAudit(t, logs)
	test.Match(t, logs.String(), `\nrole audit_it: reads \d+ of \d+ tables and views`)
}
