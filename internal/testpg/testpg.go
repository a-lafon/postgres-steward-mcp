// Package testpg gives integration tests the DSNs of the Docker fixture, connections to it, throwaway databases and
// roles. Its helpers fail the test, never skip it, when the fixture is not running.
package testpg

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

// envRO names the variable that replaces the DSN of RO, as the ones of the functions below do for theirs.
const envRO = "PGDBA_TEST_RO"

// RO returns the DSN of role pgdba_ro.
func RO(t testing.TB) string {
	t.Helper()
	return dsn(t, envRO, "pgdba_ro", 25432)
}

// RW returns the DSN of role pgdba_rw.
func RW(t testing.TB) string {
	t.Helper()
	return dsn(t, "PGDBA_TEST_RW", "pgdba_rw", 25432)
}

// Admin returns the DSN of the superuser postgres.
func Admin(t testing.TB) string {
	t.Helper()
	return dsn(t, "PGDBA_TEST_ADMIN", "postgres", 25432)
}

// Bouncer returns the DSN of role pgdba_ro through PgBouncer in transaction mode.
func Bouncer(t testing.TB) string {
	t.Helper()
	return dsn(t, "PGDBA_TEST_BOUNCER", "pgdba_ro", 26432)
}

// dsn returns the DSN from the environment or the fixture default, after checking that it answers.
func dsn(t testing.TB, env, role string, port int) string {
	t.Helper()
	d := cmp.Or(os.Getenv(env), fmt.Sprintf("postgres://%s:pgdba@localhost:%d/pgdba?sslmode=disable", role, port))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, d)
	if err != nil {
		t.Fatalf("test database unreachable (%s): %v; start the fixture with `docker compose up -d --wait`", env, err)
		return d
	}
	_ = conn.Close(ctx)
	return d
}

// DSN returns base with its database replaced by dbname.
func DSN(base, dbname string) string {
	return edit(base, func(u *url.URL) { u.Path = "/" + dbname })
}

// As returns base with its user replaced by role, whose password is the one every role of the fixture has.
func As(base, role string) string {
	return edit(base, func(u *url.URL) { u.User = url.UserPassword(role, "pgdba") })
}

func edit(dsn string, change func(*url.URL)) string {
	u, err := url.Parse(dsn)
	if err != nil {
		panic(fmt.Sprintf("testpg: parse DSN: %v", err))
	}
	change(u)
	return u.String()
}

// Conn connects to dsn and closes the connection when the test ends.
func Conn(t testing.TB, dsn string) *pgx.Conn {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.Connect(ctx, dsn)
	test.NoErr(t, err)
	t.Cleanup(func() { _ = c.Close(ctx) })
	return c
}

// Tx opens a transaction on a connection of its own to dsn, rolled back when the test ends.
func Tx(t testing.TB, dsn string) pgx.Tx {
	t.Helper()
	tx, err := Conn(t, dsn).Begin(context.Background())
	test.NoErr(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

// Querier is a connection or a transaction.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Exec runs each statement on its own.
func Exec(t testing.TB, q Querier, stmts ...string) {
	t.Helper()
	for _, s := range stmts {
		if _, err := q.Exec(context.Background(), s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// Get returns the one value that sql reads.
func Get[T any](t testing.TB, q Querier, sql string, args ...any) (v T) {
	t.Helper()
	if err := q.QueryRow(context.Background(), sql, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return v
}

// SQLState returns the code of the PostgreSQL error in err, or "".
func SQLState(err error) string {
	pe, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		return ""
	}
	return pe.Code
}

// TempDB creates an empty database with a unique name as postgres, lets pgdba_ro and pgdba_rw connect to it,
// drops it when the test ends, and returns its name.
func TempDB(t testing.TB) string {
	t.Helper()
	name := "pgdba_tmp_" + strings.ToLower(rand.Text())
	c := Conn(t, Admin(t))
	Exec(t, c, "CREATE DATABASE "+name, "GRANT CONNECT ON DATABASE "+name+" TO pgdba_ro, pgdba_rw")
	t.Cleanup(func() { Exec(t, c, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)") })
	return name
}

// Fresh creates a database with TempDB, runs stmts in it as postgres and returns the DSN of pgdba_ro for it. As gives
// the one of another role.
func Fresh(t testing.TB, stmts ...string) string {
	t.Helper()
	name := TempDB(t)
	c := Conn(t, DSN(Admin(t), name))
	Exec(t, c, stmts...)
	test.NoErr(t, c.Close(context.Background())) // the server counts what the session did once it ends
	return DSN(RO(t), name)
}

// Role creates the login role name, drops it with its grants when the test ends, and returns base for it. A database
// the role holds privileges in must be created after it, so that it is dropped first.
func Role(t testing.TB, base, name string) string {
	t.Helper()
	c := Conn(t, Admin(t))
	Exec(t, c, "CREATE ROLE "+name+" LOGIN PASSWORD 'pgdba'")
	t.Cleanup(func() { Exec(t, c, "DROP OWNED BY "+name, "DROP ROLE "+name) })
	return As(base, name)
}

// Secret is the value of the table that SecurityDefiner creates and pgdba_ro cannot read.
const Secret = "secdef-secret-value"

// SecurityDefiner creates, in the fixture database, a schema secdef_it that pgdba_ro can use, a table
// secdef_it.secret it cannot read holding Secret, and SECURITY DEFINER functions owned by postgres that return
// it: peek_stable(), peek_immutable(), peek_volatile() and peek_field(text), the last one callable as a field,
// ('x'::text).peek_field, when secdef_it is on the search path. Every new function is executable by PUBLIC. The
// schema is dropped when the test ends.
func SecurityDefiner(t testing.TB) {
	t.Helper()
	c := Conn(t, Admin(t))
	const body = " SECURITY DEFINER AS 'SELECT v FROM secdef_it.secret'"
	Exec(t, c,
		"DROP SCHEMA IF EXISTS secdef_it CASCADE",
		"CREATE SCHEMA secdef_it",
		"GRANT USAGE ON SCHEMA secdef_it TO pgdba_ro",
		"CREATE TABLE secdef_it.secret (v text)",
		"INSERT INTO secdef_it.secret VALUES ('"+Secret+"')",
		"CREATE FUNCTION secdef_it.peek_stable() RETURNS text LANGUAGE sql STABLE"+body,
		"CREATE FUNCTION secdef_it.peek_immutable() RETURNS text LANGUAGE sql IMMUTABLE"+body,
		"CREATE FUNCTION secdef_it.peek_volatile() RETURNS text LANGUAGE sql VOLATILE"+body,
		"CREATE FUNCTION secdef_it.peek_field(text) RETURNS text LANGUAGE sql STABLE"+body,
		"CREATE FUNCTION secdef_it.peek_step(text, int) RETURNS text LANGUAGE sql STABLE"+body,
		"CREATE AGGREGATE secdef_it.peek_agg(int) (SFUNC = secdef_it.peek_step, STYPE = text)",
	)
	t.Cleanup(func() { Exec(t, c, "DROP SCHEMA secdef_it CASCADE") })
}
