//go:build integration

package testpg

import (
	"context"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

func TestTempDB(t *testing.T) {
	var name string
	t.Run("use", func(t *testing.T) {
		name = TempDB(t)
		c := Conn(t, DSN(RO(t), name))
		test.Equal(t, Get[string](t, c, "SELECT string_agg(extname, ',') FROM pg_extension"), "plpgsql")
		Conn(t, DSN(RW(t), name))
		c = Conn(t, Fresh(t, "CREATE TABLE public.t AS SELECT 7 AS v", "GRANT SELECT ON public.t TO pgdba_ro"))
		test.Equal(t, Get[int](t, c, "SELECT v FROM public.t"), 7)
	})
	c := Conn(t, Admin(t))
	test.Equal(t, Get[bool](t, c, "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", name), false)
}

func TestRole(t *testing.T) {
	t.Run("use", func(t *testing.T) {
		c := Conn(t, Role(t, RO(t), "testpg_role"))
		test.Equal(t, Get[string](t, c, "SELECT current_user::text"), "testpg_role")
		_, err := Tx(t, As(RO(t), "testpg_role")).Exec(context.Background(), "SELECT * FROM public.accounts")
		test.Equal(t, SQLState(err), "42501")
	})
	c := Conn(t, Admin(t))
	test.Equal(t, Get[bool](t, c, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'testpg_role')"), false)
}

func TestDSN(t *testing.T) {
	const base = "postgres://u:p@h:5432/pgdba?sslmode=disable"
	test.Equal(t, DSN(base, "other"), "postgres://u:p@h:5432/other?sslmode=disable")
	test.Equal(t, As(base, "bob"), "postgres://bob:pgdba@h:5432/pgdba?sslmode=disable")
}

// recorder is a testing.TB whose Fatalf records the message instead of failing the test.
type recorder struct {
	testing.TB
	msg string
}

func (r *recorder) Fatalf(format string, _ ...any) { r.msg = format }

func TestFixtureDown(t *testing.T) {
	t.Setenv(envRO, "postgres://pgdba_ro:pgdba@localhost:1/pgdba?sslmode=disable")
	rec := &recorder{TB: t}
	RO(rec)
	test.Contains(t, rec.msg, "docker compose up -d --wait")
}
