//go:build integration

package health

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testmcp"
	"github.com/a-lafon/postgres-steward-mcp/internal/testpg"
)

// call returns the report of the checks that healthType names, read by the role of dsn.
func call(t *testing.T, dsn, healthType string) string {
	t.Helper()
	return testmcp.New(t, Register, dsn).OK(t, "analyze_db_health", map[string]string{"health_type": healthType})
}

// statsSince returns the start of the statistics window of the database of q, as the report writes it.
func statsSince(t *testing.T, q testpg.Querier) string {
	t.Helper()
	return testpg.Get[string](t, q, `SELECT to_char(coalesce(stats_reset, pg_postmaster_start_time()) AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI UTC')
		FROM pg_stat_database WHERE datname = current_database()`)
}

const (
	missing      = "SELECT FROM pg_catalog.no_such_relation" // a statement that fails
	missingError = `relation "pg_catalog.no_such_relation" does not exist`
)

func TestHealthyDatabase(t *testing.T) {
	// A sequence never used has no value to report, and the index of an exclusion constraint has a use without any scan,
	// even when another index has the same first column.
	dsn := testpg.Fresh(t, "CREATE SEQUENCE unused_seq", "GRANT SELECT ON SEQUENCE unused_seq TO pgdba_ro",
		"CREATE TABLE booking (room int, id int, UNIQUE (room, id), EXCLUDE USING btree (room WITH =))")
	test.Like(t, testmcp.New(t, Register, dsn).OK(t, "analyze_db_health", nil), `index        OK (bloat: no btree index of 100 MB or more to check)
connection   OK (cluster: <n> of <n> client connections used, <n> idle in transaction)
vacuum       OK
sequence     OK (no sequences)
replication  OK (primary, 0 replicas, 0 slots)
buffer       OK (no cache statistics yet)
constraint   OK
`)
}

// The traps of the fixture, seed 60_db_health.sql. A check that fails does not hide the others, one that the server does
// not implement (0A000) is no finding, and the bloat estimate does not hide the other findings on indexes.
func TestTrapsAndFailures(t *testing.T) {
	test.Swap(t, &connectionSQL, "SELECT count(*) FROM pg_class FOR UPDATE")
	test.Swap(t, &replicationSQL, missing)
	test.Swap(t, &indexBloatSQL, missing)
	index, rest, _ := strings.Cut(call(t, testpg.RO(t), "index,connection,replication,constraint"), "\n             ! rarely used ")
	test.Equal(t, index, `index        ! invalid: health.ix_invalid on health.dups
             ! duplicate: health.ix_dup_a (account_id) covered by health.ix_dup_b (account_id, created_at)
             ! duplicate on 3 partitions of health.payment_p: <partition>_customer_id_idx (customer_id) covered by idx_fk_<partition>_customer_id (customer_id); e.g. payment_p_2023
             ! bloat check failed: `+missingError)
	unused, others, _ := strings.Cut(rest, "\n")
	since := statsSince(t, testpg.Conn(t, testpg.RO(t)))
	test.Match(t, unused, `^\(<= 50 scans, over up to \d+ days? since `+since+`\): \d+ indexes, [\d.]+ MB: `, `health\.ix_unused 5\.5 MB 0 scans`,
		`health\.<partition>_customer_id_idx \(3 partitions of health\.payment_p\) 48 kB \d+ scans?`)
	test.Lacks(t, unused, "payment_p_20")
	test.Equal(t, others, "connection   skipped: FOR UPDATE is not allowed with aggregate functions\nreplication  ! check failed: "+missingError+`
constraint   ! health.orders_nv.amount_positive is NOT VALID
             ! health.child.child_parent_fk referencing health.parent is NOT VALID
`)
}

// The width of a key comes from pg_stats, which hides the columns that the role may not select and the tables under
// row-level security, holds nothing for a table never analysed, and has no width for an expression. Counted as zero, it
// would make a compact index look bloated: such an index is counted apart, with the reason.
func TestBloat(t *testing.T) {
	test.Swap(t, &bloatMinBytes, 300<<10)
	test.Swap(t, &unusedMaxScans, -1) // no "rarely used" line
	testpg.Role(t, testpg.RO(t), "health_partial")
	dsn := testpg.Fresh(t,
		// pgdba_ro may select this table but has no USAGE on its schema, like an observer on cron.job: the estimate must
		// not cast its name to regclass.
		"CREATE SCHEMA closed",
		`CREATE TABLE closed."Bloated" AS SELECT g AS id FROM generate_series(1, 20000) g`,
		`CREATE INDEX "Bloated_idx" ON closed."Bloated" (id)`,
		`DELETE FROM closed."Bloated" WHERE id % 10 <> 0`,
		"CREATE TABLE compact AS SELECT g AS a, repeat('x', 90) || g AS b FROM generate_series(1, 20000) g",
		"CREATE INDEX compact_idx ON compact (a, b)",
		"CREATE TABLE expr AS SELECT g AS id, 'someone.' || g || '@example.com' AS email FROM generate_series(1, 20000) g",
		"CREATE INDEX expr_idx ON expr (id, lower(email))",
		"CREATE TABLE secured AS SELECT generate_series(1, 20000) AS id",
		"CREATE INDEX secured_idx ON secured (id)",
		"ALTER TABLE secured ENABLE ROW LEVEL SECURITY",
		`VACUUM ANALYZE closed."Bloated", compact, expr, secured`,
		"CREATE TABLE fresh (id integer) WITH (autovacuum_enabled = false)",
		"INSERT INTO fresh SELECT generate_series(1, 20000)",
		"CREATE INDEX fresh_idx ON fresh (id)",
		`GRANT SELECT ON closed."Bloated", compact, expr, secured, fresh TO pgdba_ro`,
		"GRANT SELECT (a) ON compact TO health_partial")
	test.Like(t, call(t, dsn, "index"), `index        ! bloated: closed.Bloated_idx on closed.Bloated, ~<size> wasted of <size>
             ! bloat not estimated for 1 index of 300 kB or more: statistics not readable by pgdba_ro (estimating bloat needs SELECT on the indexed columns)
             ! bloat not estimated for 1 index of 300 kB or more: no statistics on their columns, run ANALYZE on their tables
             ! bloat not estimated for 1 index of 300 kB or more: an expression in their keys, whose width the estimate cannot read
`)
	test.Equal(t, call(t, testpg.As(dsn, "health_partial"), "index"),
		`index        ! bloat not estimated for 4 indexes of 300 kB or more: statistics not readable by health_partial (estimating bloat needs SELECT on the indexed columns)
             ! bloat not estimated for 1 index of 300 kB or more: an expression in their keys, whose width the estimate cannot read
`)
	test.Swap(t, &bloatMinBytes, 2<<20) // only compact_idx is that large
	test.Equal(t, call(t, dsn, "index"), "index        OK (bloat checked on 1 btree index of 2.0 MB or more, none wastes 2.0 MB)\n")
}

func TestWraparound(t *testing.T) {
	test.Swap(t, &xidThreshold, 1<<31) // above what any table has left
	dsn := testpg.Fresh(t, "CREATE MATERIALIZED VIEW mv AS SELECT 1 AS id")
	tables := strings.Fields(testpg.Get[string](t, testpg.Conn(t, dsn), `
SELECT string_agg(n.nspname || '.' || c.relname, ' ' ORDER BY greatest(age(c.relfrozenxid), age(t.relfrozenxid)) DESC, n.nspname, c.relname)
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace LEFT JOIN pg_class t ON c.reltoastrelid = t.oid WHERE c.relkind IN ('r', 'm')`))
	var want []string
	for _, table := range tables[:maxPerKind] {
		want = append(want, "wraparound: "+table+" has 2.1B transactions left (threshold 2.1B)")
	}
	want = append(want, fmt.Sprintf("… and %d more wraparound\n", len(tables)-maxPerKind))
	test.Equal(t, call(t, dsn, "vacuum"), "vacuum       ! "+strings.Join(want, "\n             ! "))
}

// n_live_tup restarts from zero with the statistics, while reltuples keeps the size seen by the last ANALYZE: neither is
// the live count on its own.
func TestDeadRows(t *testing.T) {
	name := testpg.TempDB(t)
	dsn := testpg.DSN(testpg.Admin(t), name)
	admin := testpg.Conn(t, dsn)
	for _, table := range []string{"analysed_after", "analysed_before", "never_analysed", "reset"} {
		testpg.Exec(t, admin, "CREATE TABLE "+table+" (id integer) WITH (autovacuum_enabled = false)")
	}
	// Each session ends before the next one starts, so that its counts reach the statistics in order.
	for _, session := range []struct{ sql, stats string }{
		{"INSERT INTO reset SELECT generate_series(1, 100000)", "0/0 0/0 0/0 100000/0"},
		{"ANALYZE reset; SELECT pg_stat_reset()", "0/0 0/0 0/0 0/0"},
		{`INSERT INTO reset SELECT generate_series(1, 12000); DELETE FROM reset WHERE id <= 5500;
			INSERT INTO analysed_after SELECT generate_series(1, 50000); INSERT INTO analysed_before SELECT generate_series(1, 50000);
			INSERT INTO never_analysed SELECT generate_series(1, 50000)`, "50000/0 50000/0 50000/0 1000/11000"},
		{"ANALYZE analysed_before", "50000/0 50000/0 50000/0 1000/11000"},
		{`DELETE FROM analysed_after WHERE id <= 12500; DELETE FROM analysed_before WHERE id <= 10000;
			DELETE FROM never_analysed WHERE id <= 12500`, "37500/12500 40000/10000 37500/12500 1000/11000"},
		{"ANALYZE analysed_after", "37500/12500 40000/10000 37500/12500 1000/11000"},
	} {
		c := testpg.Conn(t, dsn)
		testpg.Exec(t, c, session.sql)
		test.NoErr(t, c.Close(context.Background()))
		test.Eventually(t, "the statistics "+session.stats, func() bool {
			return testpg.Get[string](t, admin, "SELECT string_agg(n_live_tup || '/' || n_dead_tup, ' ' ORDER BY relname) FROM pg_stat_user_tables") == session.stats
		})
	}
	// 10,000 dead rows and 20 % are the thresholds; reset has 11,000 of about 100,000 rows.
	test.Equal(t, call(t, testpg.DSN(testpg.RO(t), name), "vacuum"), strings.ReplaceAll(`vacuum       ! dead rows: public.analysed_after 25.0% (13k dead, 38k live), no vacuum recorded since <since>
             ! dead rows: public.never_analysed 25.0% (13k dead, 38k live), no vacuum recorded since <since>
             ! dead rows: public.analysed_before 20.0% (10k dead, 40k live), no vacuum recorded since <since>
`, "<since>", statsSince(t, admin)))
}

// The range of a sequence is cut down to the type of the column it feeds, at times to one value or none. A sequence that
// goes down uses its range from the maximum. One never used is left out, one the role may not read is counted.
func TestSequences(t *testing.T) {
	dsn := testpg.Fresh(t,
		"CREATE TABLE owner (a integer, b integer, c smallint, d smallint)",
		"CREATE SEQUENCE bigint_for_integer OWNED BY owner.a", "SELECT setval('bigint_for_integer', 2100000000)",
		"CREATE SEQUENCE beyond_integer MINVALUE 3000000000 OWNED BY owner.b", "SELECT nextval('beyond_integer')",
		"CREATE SEQUENCE one_value MINVALUE 32767 OWNED BY owner.c", "SELECT nextval('one_value')",
		"CREATE SEQUENCE down_quarter INCREMENT -1 MINVALUE 1 MAXVALUE 100 START 75", "SELECT nextval('down_quarter')",
		"CREATE SEQUENCE down_full INCREMENT -1 MINVALUE 1 MAXVALUE 100 START 5", "SELECT nextval('down_full')",
		"CREATE SEQUENCE never_used",
		"CREATE SEQUENCE starts_again MAXVALUE 100 START 96 CYCLE", "SELECT nextval('starts_again')",
		"CREATE SEQUENCE overflows_first CYCLE START 32000 OWNED BY owner.d", "SELECT nextval('overflows_first')",
		`CREATE SCHEMA "Billing"`,
		`CREATE TABLE "Billing"."Legacy" ("Id" integer GENERATED BY DEFAULT AS IDENTITY (START 1954210119))`, `INSERT INTO "Billing"."Legacy" DEFAULT VALUES`,
		`GRANT USAGE ON SCHEMA "Billing" TO pgdba_ro`,
		`GRANT SELECT ON ALL SEQUENCES IN SCHEMA public, "Billing" TO pgdba_ro`,
		"CREATE SEQUENCE secret AS integer START 2000000000", "SELECT nextval('secret')")
	test.Equal(t, call(t, dsn, "sequence"), `sequence     ! public.beyond_integer (public.owner.b, integer): 100.0% used, 0 left
             ! public.one_value (public.owner.c, smallint): 100.0% used, 0 left
             ! public.down_full (bigint): 96.0% used, 4 left
             ! public.overflows_first (public.owner.d, smallint): 97.7% used, 767 left
             ! public.bigint_for_integer (public.owner.a, integer): 97.8% used, 47M left
             ! Billing.Legacy_Id_seq (Billing.Legacy.Id, integer): 91.0% used, 193M left
             ! 1 sequence not checked: grant SELECT on the unreadable sequences to pgdba_ro
`)
}

// Without pg_read_all_stats the state of the sessions of other roles is hidden: an idle transaction cannot be counted,
// and the check says so instead of reporting none.
func TestHiddenSessions(t *testing.T) {
	dsn := testpg.Role(t, testpg.RO(t), "health_nostats")
	testpg.Exec(t, testpg.Tx(t, testpg.Admin(t)), "SELECT 1")
	test.Like(t, call(t, dsn, "connection"), "connection   ! <n> of <n> sessions hidden, idle in transaction not counted for them: grant pg_read_all_stats to health_nostats to read their state\n")
	test.Match(t, call(t, testpg.RO(t), "connection"), `^connection   OK \(cluster: \d+ of \d+ client connections used, [1-9]\d* idle in transaction\)$`)
}

// Aurora refuses pg_stat_wal_receiver, which only a replica needs: a primary must report its slots without reading it.
func TestPrimaryWithoutWalReceiver(t *testing.T) {
	dsn := testpg.Fresh(t, "REVOKE SELECT ON pg_catalog.pg_stat_wal_receiver FROM PUBLIC")
	_, err := testpg.Conn(t, dsn).Exec(context.Background(), "TABLE pg_stat_wal_receiver")
	test.Err(t, err, "permission denied") // else this test would prove nothing
	admin := testpg.Conn(t, testpg.Admin(t))
	testpg.Exec(t, admin, "SELECT pg_create_physical_replication_slot('health_it_slot')")
	t.Cleanup(func() { testpg.Exec(t, admin, "SELECT pg_drop_replication_slot('health_it_slot')") })
	test.Equal(t, call(t, dsn, "replication"), "replication  ! inactive slot health_it_slot (physical)\n")
}

// The fixture is a primary: the check is told that it is a replica. A failure to read the state of the receiver leaves
// the rest of the check: 0A000, the answer of Aurora, is a fact, any other failure a finding.
func TestReplica(t *testing.T) {
	const replica = "SELECT true, 0::bigint, 1::bigint, 0::float8, 0::float8, %s::text, 'logical'::text, 'app'::text"
	for _, tt := range []struct{ slot, receiver, want string }{
		{"NULL", walReceiverSQL, "! replica is not streaming from its primary"},
		{"NULL", "SELECT count(*) > 0 FROM pg_class FOR UPDATE", "OK (replica, lag 0, receiver state not available: FOR UPDATE is not allowed with aggregate functions)"},
		{"'fake_slot'", missing, "! inactive slot fake_slot (logical), database app\n             ! receiver check failed: " + missingError},
	} {
		test.Swap(t, &replicationSQL, fmt.Sprintf(replica, tt.slot))
		test.Swap(t, &walReceiverSQL, tt.receiver)
		test.Equal(t, call(t, testpg.RO(t), "replication"), "replication  "+tt.want+"\n")
	}
}

// VACUUM FULL writes the new heap through the storage layer: its blocks are not in shared_buffers, and the first
// sequential scan reads them from disk. The partitions of tree count as one table, only three of the four large tables
// are named, and the one block of tiny is far below the 10 % of a culprit. PostgreSQL 14 and 15 also count as reads the
// blocks that an INSERT adds: the share of tree is then 40 %.
func TestBufferCulprits(t *testing.T) {
	test.Swap(t, &cacheHitThreshold, 1.01) // the hit rate depends on the inserts: any one is below
	// An autovacuum worker would read the blocks once more.
	const quiet = " WITH (autovacuum_enabled = false)"
	dsn := testpg.Fresh(t,
		"CREATE TABLE tiny"+quiet+" AS SELECT 1 AS id",
		"CREATE TABLE tree (id integer, pad text) PARTITION BY RANGE (id)",
		"CREATE TABLE tree_1 PARTITION OF tree FOR VALUES FROM (0) TO (10000)"+quiet,
		"CREATE TABLE tree_2 PARTITION OF tree FOR VALUES FROM (10000) TO (20000)"+quiet,
		"INSERT INTO tree SELECT g, repeat('x', 200) FROM generate_series(0, 19999) g",
		"CREATE TABLE t1"+quiet+" AS SELECT * FROM tree_1", "CREATE TABLE t2"+quiet+" AS TABLE t1", "CREATE TABLE t3"+quiet+" AS TABLE t1",
		"VACUUM FULL tiny, tree_1, tree_2, t1, t2, t3",
		"SELECT (SELECT count(*) FROM tiny), (SELECT count(*) FROM tree), (SELECT count(*) FROM t1), (SELECT count(*) FROM t2), (SELECT count(*) FROM t3)")
	c := testpg.Conn(t, dsn)
	test.Eventually(t, "the reads of every table", func() bool {
		return testpg.Get[int](t, c, "SELECT count(*) FROM pg_statio_user_tables WHERE heap_blks_read > 0") == 6
	})
	test.Match(t, call(t, dsn, "buffer"), `^buffer       ! table cache hit [\d.]+% \(below 101%\): public\.tree (39|40)% of disk reads, \d+ seq scans; `+
		`public\.t1 19% of disk reads, \d+ seq scans?; public\.t2 19% of disk reads, \d+ seq scans?$`)
}

// A cancelled call ends with an error, not with a report of failed checks.
func TestCancelledCall(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	_, _, err := runChecks(ctx, testmcp.New(t, Register, testpg.RO(t)).Reg.DB(), []check{{"connection", func(ctx context.Context, tx pgx.Tx) (result, error) {
		cancel()
		return checkConnection(ctx, tx)
	}}})
	test.Err(t, err, "analyze db health: context canceled")
}
