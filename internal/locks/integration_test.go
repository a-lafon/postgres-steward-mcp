//go:build integration

package locks

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testmcp"
	"github.com/a-lafon/postgres-steward-mcp/internal/testpg"
)

// call returns the two parts of the report: the lock waits and the open transactions.
func call(t *testing.T, args ...string) (locks, sessions string) {
	t.Helper()
	locks, sessions, _ = strings.Cut(testmcp.New(t, Register, args...).OK(t, "analyze_locks", nil), "-- open transactions, oldest first\n")
	return locks, sessions
}

func pid(t *testing.T, q testpg.Querier) int32 {
	t.Helper()
	return testpg.Get[int32](t, q, "SELECT pg_backend_pid()")
}

// The two contentions of the tests: {t} is a table of one row.
const (
	lockTable = "LOCK TABLE {t} IN ACCESS EXCLUSIVE MODE"
	updateRow = "UPDATE {t} SET id = id WHERE id = 1"
	readTable = "SELECT count(*) FROM {t} WHERE id <> 42 /* user=locks-secret */"
	age       = `\d\d:\d\d:\d\d`
)

// contend runs hold in an open transaction, then wait in another session, and returns once the second one waits for the
// first. Both sessions are the superuser's, so a role without pg_read_all_stats cannot read their details.
func contend(t *testing.T, hold, wait string) (table string, holder, waiter int32) {
	t.Helper()
	admin := testpg.Admin(t)
	table = "locks_it_" + strings.ToLower(rand.Text())
	in := func(sql string) string { return strings.ReplaceAll(sql, "{t}", table) }
	setup := testpg.Conn(t, admin)
	testpg.Exec(t, setup, in("CREATE TABLE {t} (id int PRIMARY KEY)"), in("INSERT INTO {t} VALUES (1)"))
	t.Cleanup(func() { testpg.Exec(t, setup, in("DROP TABLE {t}")) })

	held, waiting := testpg.Tx(t, admin), testpg.Conn(t, admin)
	holder, waiter = pid(t, held), pid(t, waiting)
	testpg.Exec(t, held, in(hold))
	testpg.Exec(t, waiting, "SET lock_timeout = '30s'") // it gives up on its own if the holder is never released
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = waiting.Exec(context.Background(), "BEGIN; "+in(wait))
	}()
	// The holder ends first: the waiter then finishes, and the table can be dropped.
	t.Cleanup(func() {
		_ = held.Rollback(context.Background())
		<-done
	})
	test.Eventually(t, "the second session to wait", func() bool {
		return testpg.Get[bool](t, setup, "SELECT EXISTS (SELECT 1 FROM pg_locks WHERE pid = $1 AND NOT granted)", waiter)
	})
	return table, holder, waiter
}

func TestLockWait(t *testing.T) {
	for _, tt := range []struct{ name, hold, wait, lock, query, mode string }{
		{"table", readTable, lockTable, "relation AccessExclusiveLock on public.{t}", "SELECT count(*) FROM {t} WHERE id <> $1", "restricted"},
		// A row-level conflict, the most common one, is a wait on the holder's transaction id, which names no table.
		{"row", updateRow, updateRow, "transactionid ShareLock", "UPDATE {t} SET id = id WHERE id = $1", "unrestricted"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			table, holder, waiter := contend(t, tt.hold, tt.wait)
			locks, sessions := call(t, "--access-mode="+tt.mode, testpg.RO(t))
			lock, query := strings.ReplaceAll(tt.lock, "{t}", table), regexp.QuoteMeta(strings.ReplaceAll(tt.query, "{t}", table))
			test.Match(t, locks,
				fmt.Sprintf("^-- 1 chain, root pid %d, idle in transaction for %s, 1 session waiting$", holder, age),
				fmt.Sprintf("^%d,%s,%s,%d,%d,idle in transaction,%s,%s$", waiter, age, lock, holder, holder, age, query))
			test.Match(t, sessions, fmt.Sprintf("(?s)^%d,postgres,[^\n]*,idle in transaction,[^\n]*,%s\n.*^%d,postgres,[^\n]*,active,[^\n]*,Lock: ", holder, query, waiter))
			test.Lacks(t, locks+sessions, "locks-secret", "pg_terminate_backend", "pg_cancel_backend")
		})
	}
}

func TestNoLockWait(t *testing.T) {
	locks, sessions := call(t, testpg.RO(t))
	test.Equal(t, locks, emptyLine)
	test.Contains(t, sessions, "pid,user,application,state,")
}

func TestLongestWaitFirst(t *testing.T) {
	_, _, first := contend(t, readTable, lockTable)
	time.Sleep(1500 * time.Millisecond)
	_, _, second := contend(t, updateRow, updateRow)
	locks, _ := call(t, testpg.RO(t))
	test.Match(t, locks, fmt.Sprintf("^%d,.*\n%d,", first, second))
}

func TestWithoutReadAllStats(t *testing.T) {
	table, holder, waiter := contend(t, readTable, lockTable)
	dsn := testpg.Role(t, testpg.RO(t), "locks_it")
	const note = "-- session details hidden: grant pg_read_all_stats to locks_it to read waits, states and query texts\n"
	locks, sessions := call(t, dsn)
	test.Contains(t, locks, note, fmt.Sprintf(`%d,\N,relation AccessExclusiveLock on public.%s,%d,%d,\N,\N,\N`+"\n", waiter, table, holder, holder))
	test.Match(t, sessions, `^-- \d+ sessions of other roles not listed: grant pg_read_all_stats to locks_it to read their transactions$`)
	test.Lacks(t, sessions, fmt.Sprintf("\n%d,", holder))

	// PostgreSQL 14 masks pg_stat_activity on membership, so a NOINHERIT member reads the details there; 15 and up mask
	// on privileges, so it reads nothing. On both, the note goes out exactly when a cell is hidden.
	testpg.Exec(t, testpg.Conn(t, testpg.Admin(t)), "ALTER ROLE locks_it NOINHERIT", "GRANT pg_read_all_stats TO locks_it")
	locks, _ = call(t, dsn)
	test.Contains(t, locks, fmt.Sprintf("\n%d,", waiter))
	test.Equal(t, strings.Contains(locks, note), strings.Contains(locks, fmt.Sprintf(`%d,\N,`, waiter)), "note, as hidden cells")
}

// A call made while another one runs does not list the server itself, but lists a session of the same role from another
// program. Behind a transaction pooler, PgBouncer sets the client's application_name on the connection it lends.
func TestLeavesOutTheServersOwnSessions(t *testing.T) {
	for name, dsn := range map[string]string{"direct": testpg.RO(t), "pgbouncer": testpg.Bouncer(t)} {
		t.Run(name, func(t *testing.T) {
			other := pid(t, testpg.Tx(t, dsn))
			c := testmcp.New(t, Register, dsn)
			test.NoErr(t, c.Reg.DB().ReadOnly(context.Background(), func(_ context.Context, tx pgx.Tx) error {
				_, sessions, _ := strings.Cut(c.OK(t, "analyze_locks", nil), "-- open transactions")
				test.Lacks(t, sessions, fmt.Sprintf("\n%d,", pid(t, tx)))
				test.Contains(t, sessions, fmt.Sprintf("\n%d,", other))
				return nil
			}))
		})
	}
}

// People who share a role each run their own server: the open transaction of another person's server is reported,
// under the name that server declares.
func TestListsAnotherPersonsServer(t *testing.T) {
	theirs := db.ApplicationName(map[string]string{"application_name": "someone-else"})
	other := testpg.Tx(t, testpg.RO(t)+"&application_name="+url.QueryEscape(theirs))
	p := pid(t, other)
	_, sessions := call(t, testpg.RO(t))
	test.Contains(t, sessions, fmt.Sprintf("\n%d,pgdba_ro,%s,", p, theirs))
}

// A pid and its tx_start name one transaction: the command a person pastes with both ends that transaction, under
// any time zone, and finds nothing when tx_start is not the one the tool reported.
func TestTxStartNamesTheTransaction(t *testing.T) {
	holder := testpg.Conn(t, testpg.RW(t))
	testpg.Exec(t, holder, "BEGIN", "SELECT 1")
	p := pid(t, holder)
	_, sessions := call(t, testpg.RO(t))
	row := regexp.MustCompile(fmt.Sprintf(`(?m)^%d,(?:[^,]*,){3}(\d{4}-\d\d-\d\d %s(?:\.\d+)?\+00),`, p, age)).FindStringSubmatch(sessions)
	if row == nil {
		t.Fatalf("no tx_start in UTC for pid %d in:\n%s", p, sessions)
	}
	admin := testpg.Conn(t, testpg.Admin(t))
	testpg.Exec(t, admin, "SET TimeZone = 'Asia/Tokyo'")
	for _, tt := range []struct {
		txStart string
		ends    int
	}{{"2000-01-01 00:00:00+00", 0}, {row[1], 1}, {row[1], 0}} {
		test.Equal(t, holder.Ping(context.Background()) == nil, tt.txStart != row[1] || tt.ends == 1, "session alive before ", tt)
		test.Equal(t, testpg.Get[int](t, admin, fmt.Sprintf("SELECT count(pg_terminate_backend(pid, 5000)) FROM pg_stat_activity "+
			"WHERE pid = %d AND xact_start = '%s' AND backend_type = 'client backend'", p, tt.txStart)), tt.ends, tt.txStart)
	}
}
