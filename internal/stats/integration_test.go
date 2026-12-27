//go:build integration

package stats

import (
	"strings"
	"sync"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testmcp"
	"github.com/a-lafon/postgres-steward-mcp/internal/testpg"
)

const tool = "get_top_queries"

// In a database of its own, two statements dwarf those of the server: twice leads by total time, once by mean time. The
// longest one runs in another database, which no ranking shows.
func TestTopQueries(t *testing.T) {
	dsn := testpg.Fresh(t, "CREATE EXTENSION pg_stat_statements",
		"SELECT pg_stat_statements_reset(0, oid, 0) FROM pg_database WHERE datname = current_database()")
	unprivileged := testpg.Role(t, dsn, "stats_it") // pgdba_ro holds pg_read_all_stats
	const twice = "SELECT pg_sleep(0.75) AS twice"
	var wg sync.WaitGroup
	for dsn, statements := range map[string][]string{
		dsn:          {twice, twice, "SELECT\n\t1   AS\n    marker /* user=secret */"},
		unprivileged: {"SELECT pg_sleep(1) AS once"},
		testpg.RO(t): {"SELECT pg_sleep(2) AS elsewhere"},
	} {
		c := testpg.Conn(t, dsn)
		wg.Go(func() { testpg.Exec(t, c, statements...) })
	}
	wg.Wait()

	admin := testpg.Conn(t, testpg.As(dsn, "postgres"))
	since := ", database " + testpg.Get[string](t, admin, "SELECT current_database()") + ", statistics since <n>-<n>-<n> <n>:<n>:<n>+00\n"
	const (
		header = "calls,total_ms,mean_ms,rows,query\n"
		more   = "-- 2 rows, truncated (more than 2), <ms>\n-- Change limit (at most 100) or sort_by to see other queries.\n"
	)
	logs := test.Log(t)
	c := testmcp.New(t, Register, dsn)
	test.Like(t, c.OK(t, tool, `{"sort_by":"total_time","limit":2}`), "-- by total_time"+since+header+
		"2,<n>,<n>,2,SELECT pg_sleep($1) AS twice\n1,<n>,<n>,1,SELECT pg_sleep($1) AS once\n"+more)
	test.Like(t, c.OK(t, tool, `{"sort_by":"mean_time","limit":2}`), "-- by mean_time"+since+header+
		"1,<n>,<n>,1,SELECT pg_sleep($1) AS once\n2,<n>,<n>,2,SELECT pg_sleep($1) AS twice\n"+more)
	test.Contains(t, c.OK(t, tool, `{"sort_by":"mean_time"}`), "\n-- 10 rows, truncated (more than 10), ")

	// A sleep touches no block and writes no WAL: its share is 0, or NULL when no statement did.
	test.Eventually(t, "the last statements of the server", func() bool { return strings.Contains(logs.String(), "role pgdba_ro: ") })
	resources := c.OK(t, tool, `{"limit":2}`)
	shares := testpg.Get[string](t, admin, `SELECT concat_ws(',', '0.0',
		CASE sum(shared_blks_read) WHEN 0 THEN '\N' ELSE '0.0' END,
		CASE sum(shared_blks_dirtied) WHEN 0 THEN '\N' ELSE '0.0' END,
		CASE sum(wal_bytes) WHEN 0 THEN '\N' ELSE '0.0' END)
		FROM pg_stat_statements JOIN pg_database d ON d.oid = dbid WHERE datname = current_database()`)
	test.Like(t, resources, "-- by resources"+since+"calls,total_ms,mean_ms,time_pct,blks_accessed_pct,blks_read_pct,blks_dirtied_pct,wal_pct,query\n"+
		"2,<n>,<n>,<n>,"+shares+",SELECT pg_sleep($1) AS twice\n1,<n>,<n>,<n>,"+shares+",SELECT pg_sleep($1) AS once\n"+more)

	// pg_stat_statements keeps the literals of a utility statement and the comments of every statement.
	testpg.Exec(t, admin, "ALTER ROLE stats_it PASSWORD 'pgdba'")
	test.Contains(t, testpg.Get[string](t, admin, "SELECT string_agg(query, ' ') FROM pg_stat_statements"),
		"/* user=secret */", "PASSWORD 'pgdba'", "SELECT pg_sleep($1) AS elsewhere")
	all := c.OK(t, tool, `{"sort_by":"total_time","limit":100}`)
	test.Contains(t, all, ",SELECT $1 AS marker\n", ",ALTER ROLE stats_it PASSWORD $1\n")
	test.Lacks(t, all, "secret", "'pgdba'", "elsewhere")

	c = testmcp.New(t, Register, unprivileged)
	const hidden = " hidden: grant pg_read_all_stats to stats_it to read them\n"
	test.Like(t, c.OK(t, tool, `{"sort_by":"total_time","limit":2}`), "-- by total_time"+since+"-- 1 of 2 query texts"+hidden+header+
		"2,<n>,<n>,2,<insufficient privilege>\n1,<n>,<n>,1,SELECT pg_sleep($1) AS once\n"+more)
	test.Contains(t, c.OK(t, tool, `{"sort_by":"total_time","limit":1}`), "\n-- query texts"+hidden)
}

func TestExtensionVersions(t *testing.T) {
	test.Equal(t, testmcp.New(t, Register, testpg.Fresh(t)).Fails(t, tool, nil), "ERROR: pg_stat_statements is not installed in this database: "+
		"run CREATE EXTENSION pg_stat_statements; it also requires shared_preload_libraries = 'pg_stat_statements'")
	for version, since := range map[string]string{"1.8": "unknown", "1.9": `\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\+00`} {
		dsn := testpg.Fresh(t, "CREATE EXTENSION pg_stat_statements VERSION '"+version+"'")
		test.Match(t, testmcp.New(t, Register, dsn).OK(t, tool, nil), "^-- by resources, database \\S+, statistics since "+since+"$")
	}
}
