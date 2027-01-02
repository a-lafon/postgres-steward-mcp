//go:build integration

package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testpg"
)

// noAudit leaves out the role audit, which opens a connection of its own: one connection then serves every call.
const noAudit = "--access-mode=unrestricted"

// stmt is a function for a runner, which runs sql.
func stmt(sql string) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, sql)
		return err
	}
}

// read returns the one value that sql reads in a read-only call, once the pool is idle.
func read[T any](t testing.TB, d *DB, sql string) (v T) {
	t.Helper()
	test.NoErr(t, d.ReadOnly(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, sql).Scan(&v)
	}))
	idle(t, d)
	return v
}

// idle waits until every connection is cleaned and back in the pool: the next call reuses one.
func idle(t testing.TB, d *DB) {
	t.Helper()
	test.Eventually(t, "the connections to come back to the pool", func() bool {
		s := d.pool.Stat()
		return s.IdleConns() == s.TotalConns()
	})
}

// Every transaction runs under these settings, whatever the role has, on a new connection and on a reused one. Behind
// PgBouncer, the DISCARD ALL of a release resets application_name to the value the server connection started with, and
// PgBouncer keeps that value for the client.
func TestSettings(t *testing.T) {
	role := testpg.Role(t, testpg.RO(t), "settings_it")
	const set = "ALTER ROLE settings_it SET "
	a := testpg.Conn(t, testpg.Admin(t))
	testpg.Exec(t, a, set+"bytea_output = 'escape'", set+"client_encoding = 'SJIS'", set+"DateStyle = 'German'",
		set+"IntervalStyle = 'iso_8601'", set+"TimeZone = 'Asia/Tokyo'", "GRANT pgdba_ro TO settings_it")
	_, err := a.Exec(context.Background(), set+"standard_conforming_strings = off")
	if testpg.Get[int](t, a, "SELECT current_setting('server_version_num')::int") >= 190000 {
		test.Equal(t, testpg.SQLState(err), "0A000", "PostgreSQL 19 refuses the value off")
	} else {
		test.NoErr(t, err)
	}
	const settings = `SELECT concat_ws(' | ', (SELECT application_name FROM pg_stat_activity WHERE pid = pg_backend_pid()),
		(SELECT string_agg(current_setting(name), ' | ') FROM unnest('{bytea_output,client_encoding,DateStyle,IntervalStyle,standard_conforming_strings,
			TimeZone,statement_timeout,lock_timeout,idle_in_transaction_session_timeout,transaction_read_only,search_path}'::text[]) AS name),
		(SELECT count(*) > 0 FROM customers))` // a table of the search_path
	want := ApplicationName(nil) + " | hex | UTF8 | ISO, YMD | postgres | on | UTC | 1s | 10s | 1min | on | schema_tools,public | t"
	for name, uri := range map[string]string{"direct": role, "pgbouncer": testpg.Bouncer(t)} {
		d := open(t, noAudit, "--statement-timeout=1s", uri+"&search_path=schema_tools,public")
		for range 2 {
			test.Equal(t, read[string](t, d, settings), want, name)
		}
		test.Equal(t, d.pool.Stat().NewConnsCount(), 1, "connections opened, ", name)

		c, err := d.pool.Acquire(context.Background())
		test.NoErr(t, err)
		test.Equal(t, testpg.Get[string](t, c, "SELECT current_setting('statement_timeout')"), "0", "outside a transaction, ", name)
		c.Release()
		// A call that times out leaves a connection that works.
		test.Equal(t, testpg.SQLState(d.ReadOnly(context.Background(), stmt("SELECT pg_sleep(5)"))), "57014", name)
		test.Equal(t, testpg.SQLState(d.ReadOnly(context.Background(), stmt("CREATE TABLE t (x int)"))), "25006", name)
	}
}

// The role of a hint is the one whose rights PostgreSQL checks, which is not always the user of the URI.
func TestRole(t *testing.T) {
	a := testpg.Conn(t, testpg.Admin(t))
	d := open(t, noAudit, testpg.Role(t, testpg.RO(t), "alias_it"))
	testpg.Exec(t, a, "GRANT pgdba_ro TO alias_it", "ALTER ROLE alias_it SET role = 'pgdba_ro'")
	test.Equal(t, d.Role(), "alias_it")
	test.NoErr(t, d.ReadOnly(context.Background(), stmt("SELECT 1")))
	test.Equal(t, d.Role(), "pgdba_ro")
}

// The three timeouts are the smaller of the server's value and the one that the role or the database has, where 0 means
// no limit. The steps add up.
func TestTimeoutsNeverExceedTheDatabaseSettings(t *testing.T) {
	const timeouts = "SELECT concat_ws(' ', current_setting('statement_timeout'), current_setting('lock_timeout'), current_setting('idle_in_transaction_session_timeout'))"
	a, name := testpg.Conn(t, testpg.Admin(t)), testpg.TempDB(t)
	dsn := testpg.Role(t, testpg.DSN(testpg.RO(t), name), "timeouts_it")
	inDB, ofRole, ofRoleInDB := "ALTER DATABASE "+name+" SET ", "ALTER ROLE timeouts_it SET ", "ALTER ROLE timeouts_it IN DATABASE "+name+" SET "
	for _, step := range []struct {
		set        []string
		flag, want string
	}{
		{nil, "30s", "30s 10s 1min"},
		{[]string{inDB + "statement_timeout = '1min'", inDB + "idle_in_transaction_session_timeout = '20s'"}, "30s", "30s 10s 20s"},
		{[]string{ofRole + "lock_timeout = '2s'"}, "30s", "30s 2s 20s"},
		{[]string{ofRoleInDB + "statement_timeout = '3s'", ofRoleInDB + "lock_timeout = '500ms'"}, "30s", "3s 500ms 20s"},
		{nil, "1500ms", "1500ms 500ms 20s"},
		{[]string{ofRoleInDB + "statement_timeout = 0", ofRoleInDB + "lock_timeout = 0", ofRoleInDB + "idle_in_transaction_session_timeout = 0"}, "30s", "30s 10s 1min"},
	} {
		testpg.Exec(t, a, step.set...)
		d := open(t, noAudit, "--statement-timeout="+step.flag, dsn)
		// Twice: the second call reuses the connection on which the first one set the server's values.
		for range 2 {
			test.Equal(t, read[string](t, d, timeouts), step.want, step.set, step.flag)
		}
		test.Equal(t, d.pool.Stat().NewConnsCount(), 1, "connections opened")
	}

	testpg.Exec(t, a, ofRoleInDB+"statement_timeout = '500ms'")
	start := time.Now()
	err := open(t, noAudit, dsn).ReadOnly(context.Background(), stmt("SELECT pg_sleep(5)"))
	if te, ok := errors.AsType[*TimeoutError](err); !ok || te.Limit != "500ms" || testpg.SQLState(err) != "57014" || time.Since(start) > 2*time.Second {
		t.Errorf("after %v: %v", time.Since(start), err)
	}

	// PgBouncer opens its server connections as the client's role, so they have the role's settings too. Only new ones
	// read them.
	const restart = "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = 'pgdba_ro' AND datname = 'pgdba'"
	testpg.Exec(t, a, "ALTER ROLE pgdba_ro IN DATABASE pgdba SET statement_timeout = '2s'", restart)
	t.Cleanup(func() { testpg.Exec(t, a, "ALTER ROLE pgdba_ro IN DATABASE pgdba RESET statement_timeout", restart) })
	d := open(t, noAudit, testpg.Bouncer(t))
	for range 2 {
		test.Equal(t, read[string](t, d, timeouts), "2s 10s 1min", "pgbouncer")
	}
}

// Only a read-write call that succeeds commits. A panic goes on once its transaction is rolled back. A transaction that
// does not end as asked costs its connection.
func TestRunners(t *testing.T) {
	a, d := testpg.Conn(t, testpg.Admin(t)), open(t, noAudit, testpg.RO(t))
	succeed := func(pgx.Tx) error { return nil }
	fail := func(pgx.Tx) error { return errors.New("boom") }
	for _, tt := range []struct {
		name   string
		run    func(context.Context, func(context.Context, pgx.Tx) error) error
		fn     func(pgx.Tx) error
		want   string
		opened int64
	}{
		{"read-only", d.ReadOnly, succeed, "<nil>, aborted", 1},
		{"read-only, failed", d.ReadOnly, fail, "boom, aborted", 1},
		{"read-write", d.ReadWrite, succeed, "<nil>, committed", 1},
		{"read-write, longer than the cleanup may take", d.ReadWrite, func(pgx.Tx) error {
			time.Sleep(cleanupTimeout + 100*time.Millisecond)
			return nil
		}, "<nil>, committed", 1},
		{"read-write, failed", d.ReadWrite, fail, "boom, aborted", 1},
		{"read-write, panicked", d.ReadWrite, func(pgx.Tx) error { panic("boom") }, "panic: boom, aborted", 1},
		{"read-write, refused by the commit", d.ReadWrite, func(tx pgx.Tx) error {
			testpg.Exec(t, tx, "CREATE TEMP TABLE twice (x int UNIQUE DEFERRABLE INITIALLY DEFERRED)", "INSERT INTO twice VALUES (1), (1)")
			return nil
		}, `commit: ERROR: duplicate key value violates unique constraint "twice_x_key" (SQLSTATE 23505), aborted`, 1},
		{"the call after it", d.ReadWrite, succeed, "<nil>, committed", 2},
	} {
		var xid string
		err := func() (err error) {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("panic: %v", r)
				}
			}()
			return tt.run(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
				xid = testpg.Get[string](t, tx, "SELECT pg_current_xact_id()::text")
				return tt.fn(tx)
			})
		}()
		test.Equal(t, fmt.Sprintf("%v, %s", err, testpg.Get[string](t, a, "SELECT pg_xact_status($1::text::xid8)", xid)), tt.want, tt.name)
		test.Equal(t, d.pool.Stat().NewConnsCount(), tt.opened, "connections opened, ", tt.name)
		idle(t, d)
	}
}

// Two statements in one string are refused before the first one runs, in a savepoint too, after which the transaction
// goes on.
func TestSingleStatement(t *testing.T) {
	d := open(t, noAudit, testpg.RO(t))
	test.NoErr(t, d.ReadOnly(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
		sp, err := tx.Begin(ctx)
		test.NoErr(t, err)
		test.Equal(t, testpg.SQLState(stmt("SELECT 1; SELECT 2")(ctx, sp)), "42601")
		test.NoErr(t, sp.Rollback(ctx))
		tag, err := tx.Exec(ctx, "SELECT generate_series(1, 3)")
		test.Equal(t, tag.String(), "SELECT 3")
		test.NoErr(t, err)
		_, err = Select[struct{}](ctx, tx, "SELECT 1; SELECT 2")
		test.Equal(t, testpg.SQLState(err), "42601")
		return nil
	}))
	test.Equal(t, testpg.SQLState(d.ReadOnly(context.Background(), stmt("SELECT 1; SELECT 2"))), "42601")
	test.Equal(t, testpg.SQLState(d.ReadWrite(context.Background(), stmt("SELECT 1; SELECT 2"))), "42601")
}

// The server finds pg_stat_statements and hypopg where Supabase installs them, in a schema that no role has in its
// search_path. A schema named in the URI still comes first.
func TestExtensionSchema(t *testing.T) {
	dsn := testpg.Fresh(t, `CREATE SCHEMA "Ext"`, `CREATE EXTENSION hypopg SCHEMA "Ext"`, `CREATE EXTENSION pg_stat_statements SCHEMA "Ext"`,
		`GRANT USAGE ON SCHEMA "Ext" TO pgdba_ro`)
	const found = `SELECT concat_ws(' | ', current_setting('search_path'), to_regclass('pg_stat_statements'), to_regproc('hypopg_reset'))`
	for uri, path := range map[string]string{"": `"$user", public, "Ext"`, "&search_path=audit": `audit, "Ext"`} {
		test.Equal(t, read[string](t, open(t, noAudit, dsn+uri), found), path+" | pg_stat_statements | hypopg_reset", uri)
	}
}

// What a call leaves on its connection is gone when the next one gets it, even where hypopg is in a schema outside the
// search_path of the role, as on Supabase. The second time, the release knows of hypopg from Info, although an older answer of the
// catalog, from before the extension was installed, is stored last.
func TestNothingLeaksToTheNextCall(t *testing.T) {
	dsn := testpg.Fresh(t, "CREATE SCHEMA ext", "CREATE EXTENSION hypopg SCHEMA ext", "GRANT USAGE ON SCHEMA ext TO pgdba_ro",
		"CREATE TABLE t (x int)", "GRANT SELECT ON t TO pgdba_ro") // hypopg 1.4.6 asks for it
	d := open(t, noAudit, dsn)
	const residue = `SELECT concat_ws(' ', pg_backend_pid(), (SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid()),
		(SELECT count(*) FROM hypopg()), (SELECT count(*) FROM pg_prepared_statements), current_setting('work_mem'))`
	clean := read[string](t, d, residue)
	test.Match(t, clean, `^\d+ 0 0 0 4MB$`)
	for range 2 {
		test.NoErr(t, d.ReadWrite(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
			testpg.Exec(t, tx, "SELECT pg_advisory_lock(42)", "SELECT hypopg_create_index('CREATE INDEX ON t (x)')", "PREPARE p AS SELECT 1", "SET work_mem = '1MB'")
			test.Match(t, testpg.Get[string](t, tx, residue), `^\d+ 1 1 1 1MB$`)
			return nil
		}))
		idle(t, d)
		test.Equal(t, read[string](t, d, residue), clean)
		_, err := d.Info(context.Background())
		test.NoErr(t, err)
		idle(t, d)
		d.hypopg.set(false)
	}
}

// Twenty calls at once share MaxConns connections with the role audit, and none fails.
func TestPoolBound(t *testing.T) {
	d := open(t, testpg.RO(t))
	var calls sync.WaitGroup
	for range 20 {
		calls.Go(func() {
			if err := d.ReadOnly(context.Background(), stmt("SELECT pg_sleep(0.1)")); err != nil {
				t.Error(err)
			}
		})
	}
	calls.Wait()
	test.Equal(t, d.pool.Stat().NewConnsCount(), MaxConns, "connections opened")
}

// A connection that the server closed between two calls is replaced without an error: by an administrator, or by
// idle_session_timeout, whose code 57P05 is no connection error. Nothing is tried again once the function has started,
// nor when the server refuses the settings.
func TestRetry(t *testing.T) {
	a := testpg.Conn(t, testpg.Admin(t))
	dsn := testpg.Role(t, testpg.RO(t), "retry_it")
	for _, end := range []string{"SELECT pg_terminate_backend(%d)", "SELECT %d"} {
		d := open(t, noAudit, dsn)
		first := read[int32](t, d, "SELECT pg_backend_pid()")
		testpg.Exec(t, a, fmt.Sprintf(end, first))
		test.Eventually(t, "the backend to end", func() bool {
			return testpg.Get[int](t, a, "SELECT count(*) FROM pg_stat_activity WHERE pid = $1", first) == 0
		})
		if second := read[int32](t, d, "SELECT pg_backend_pid()"); second == first {
			t.Errorf("the second call ran on backend %d too", first)
		}
		testpg.Exec(t, a, "ALTER ROLE retry_it SET idle_session_timeout = '200ms'")
	}

	runs := 0
	err := open(t, noAudit, testpg.RO(t)).ReadOnly(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
		runs++
		return stmt("SELECT pg_terminate_backend(pg_backend_pid())")(ctx, tx)
	})
	test.Equal(t, isConnError(err), true, err)
	test.Equal(t, runs, 1)

	d := open(t, noAudit, testpg.RO(t)+"&search_path=a,,b")
	test.Equal(t, testpg.SQLState(d.ReadOnly(context.Background(), stmt("SELECT 1"))), "22023")
	test.Equal(t, d.pool.Stat().NewConnsCount(), 1, "connections opened for a search_path that the server refuses")
}

// A tool that misses an extension answers "run CREATE EXTENSION ...", which has to work without a restart: what the
// server read of the extensions expires.
func TestExtensionInstalledLater(t *testing.T) {
	test.Swap(t, &infoTTL, time.Hour)
	dsn := testpg.Fresh(t)
	d := open(t, noAudit, dsn)
	version := read[string](t, d, "SHOW server_version_num")
	known := func() string {
		info, err := d.Info(context.Background())
		test.NoErr(t, err)
		test.Equal(t, fmt.Sprint(info.VersionNum), version)
		var vectors map[uint32]bool
		test.NoErr(t, d.ReadOnly(context.Background(), func(ctx context.Context, tx pgx.Tx) (err error) {
			vectors, err = d.VectorTypes(ctx, tx)
			return err
		}))
		idle(t, d)
		return fmt.Sprintf("%v, %d types", info.Extensions, len(vectors))
	}
	test.Equal(t, known(), "map[plpgsql:1.0], 0 types")
	testpg.Exec(t, testpg.Conn(t, testpg.As(dsn, "postgres")), "CREATE EXTENSION vector")
	test.Equal(t, known(), "map[plpgsql:1.0], 0 types")
	infoTTL = 0
	test.Match(t, known(), `^map\[plpgsql:1\.0 vector:\d\S+\], 2 types$`)
}

// An RDS token expires after 15 minutes: each new connection must log in with what the command prints by then.
func TestPasswordCommandRenewsThePassword(t *testing.T) {
	dsn := testpg.Role(t, testpg.RO(t), "password_it")
	a, file := testpg.Conn(t, testpg.Admin(t)), filepath.Join(t.TempDir(), "token")
	token := func(s string) { test.NoErr(t, os.WriteFile(file, []byte(s+"\n"), 0o600)) }
	token("pgdba")
	d := open(t, noAudit, "--password-command=cat '"+file+"'", strings.NewReplacer(":pgdba@", "@", "sslmode=disable", "sslmode=require").Replace(dsn))
	test.Equal(t, read[bool](t, d, "SELECT ssl FROM pg_stat_ssl WHERE pid = pg_backend_pid()"), true, "TLS")

	testpg.Exec(t, a, "ALTER ROLE password_it PASSWORD 'second'")
	token("second")
	d.pool.Reset() // the open connection keeps working: only a new one reads the command
	test.Equal(t, read[string](t, d, "SELECT current_user::text"), "password_it")

	token("expired-pw")
	d.pool.Reset()
	for byCommand, d := range map[bool]*DB{true: d, false: open(t, strings.Replace(dsn, ":pgdba@", ":expired-pw@", 1))} {
		err := d.ReadOnly(context.Background(), stmt("SELECT 1"))
		ce, ok := errors.AsType[*ConnectError](err)
		if !ok || ce.PasswordCommand != byCommand || testpg.SQLState(err) != "28P01" || strings.Contains(err.Error(), "expired-pw") {
			t.Errorf("wrong password, from the command %t: %v", byCommand, err)
		}
	}
}
