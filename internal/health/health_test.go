package health

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/a-lafon/postgres-steward-mcp/internal/format"
	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testmcp"
)

func TestHealthType(t *testing.T) {
	const all = "index connection vacuum sequence replication buffer constraint"
	for in, want := range map[string]string{"all": all, "vacuum,all": all, "constraint, Index": "index constraint", "INDEX,index": "index", " buffer ": "buffer"} {
		checks, err := parseTypes(in)
		test.NoErr(t, err)
		var got []string
		for _, c := range checks {
			got = append(got, c.name)
		}
		test.Equal(t, strings.Join(got, " "), want, in)
	}
	c := testmcp.New(t, Register, testmcp.NoDB)
	for _, in := range []string{"index,", "", "nope", "index,,vacuum", "all,x"} {
		test.Equal(t, c.Fails(t, "analyze_db_health", map[string]string{"health_type": in}),
			`ERROR: invalid health_type "`+in+`": valid values are all, buffer, connection, constraint, index, replication, sequence, vacuum`)
	}
	// The report gives the threshold on an OK line only: with another finding, the description is where it is read.
	test.Contains(t, toolDescription, "bloated (btree, "+format.Size(bloatMinBytes)+" wasted or more)")
}

// body is what write puts in a section, without the indentation.
func body(write func(s *section)) string {
	var s section
	write(&s)
	return strings.TrimSpace(strings.ReplaceAll(s.text(), strings.Repeat(" ", nameWidth), ""))
}

func TestRender(t *testing.T) {
	since := time.Date(2026, 10, 23, 8, 0, 0, 0, time.UTC)
	onPartition := indexInfo{Schema: "s", Table: "p1", Name: "p1_id_idx", Columns: []string{"id"}, Root: "s.p"}
	covering := onPartition
	covering.Name = "fk_p1"
	unused := []unusedIndex{
		{"s", "p1_a_idx", 1024, 1, "p1", "s.p", since, 5},
		{"s", "p2_a_idx", 1024, 2, "p2", "s.p", since, 5},
		{"s", "i0", 2048, 1, "t", "", since, 1},
	}
	var wraparound []wraparoundTable
	for i := range 13 {
		unused = append(unused, unusedIndex{Schema: "s", Name: fmt.Sprint("i", i+1)})
		wraparound = append(wraparound, wraparoundTable{"s", fmt.Sprint("t", i), int64(i)})
	}
	ten := body(vacuumResult{Wraparound: wraparound[:10]}.render)
	test.Equal(t, strings.Count(ten, "\n"), 9)

	for _, tt := range []struct {
		found result
		want  string
	}{
		{indexResult{Large: 4}, "OK (bloat checked on 4 btree indexes of 100 MB or more, none wastes 100 MB)"},
		{indexResult{Duplicates: []dupPair{{onPartition, covering}}}, "! duplicate: s.p1_id_idx (id) covered by s.fk_p1 (id)"},
		{indexResult{Duplicates: []dupPair{{indexInfo{Schema: "s", Name: "i1", Columns: []string{"a"}},
			indexInfo{Schema: "s", Name: "i2", Columns: []string{"a"}, Included: []string{"b", "c"}}}}}, "! duplicate: s.i1 (a) covered by s.i2 (a) INCLUDE (b, c)"},
		{indexResult{Unused: unused[:3]}, "! rarely used (<= 50 scans, over up to 5 days since 2026-10-23 08:00 UTC): 3 indexes, 4.0 kB: " +
			"s.<partition>_a_idx (2 partitions of s.p) 2.0 kB 3 scans, s.i0 2.0 kB 1 scan"},
		{indexResult{Unused: unused[2:]}, "! rarely used (<= 50 scans, over up to 1 day since 2026-10-23 08:00 UTC): 14 indexes, 2.0 kB: " +
			"s.i0 2.0 kB 1 scan, s.i1 0 bytes 0 scans, s.i2 0 bytes 0 scans, s.i3 0 bytes 0 scans, s.i4 0 bytes 0 scans, " +
			"s.i5 0 bytes 0 scans, s.i6 0 bytes 0 scans, s.i7 0 bytes 0 scans, s.i8 0 bytes 0 scans, s.i9 0 bytes 0 scans, …"},
		{connectionResult{Total: 400, Limit: 500, IdleInTx: 100}, "OK (cluster: 400 of 500 client connections used, 100 idle in transaction)"},
		{connectionResult{Total: 401, Limit: 500, IdleInTx: 101}, "! 401 of 500 client connections used (threshold 80%; " +
			"the limit is max_connections minus the reserved ones)\n! 101 idle in transaction (threshold 100)"},
		{connectionResult{Total: 400, Limit: 500, IdleInTx: 101}, "! 101 idle in transaction (threshold 100)"},
		{vacuumResult{wraparound, []deadRowsTable{{"s", "t", 1, 3, &since, since}}}, ten + "\n! … and 3 more wraparound\n" +
			"! dead rows: s.t 25.0% (1 dead, 3 live), last vacuum 2026-10-23 08:00 UTC"},
		{sequenceResult{Readable: 2}, "OK"},
		{constraintResult{{Schema: "s", Table: "t", Name: "c\n! forged"}}, `! s.t.c\n! forged is NOT VALID`},
		{replicationResult{Replicas: 2, Slots: 3}, "OK (primary, 2 replicas, 3 slots)"},
		{replicationResult{Replicas: 2, Lag: new(299.0)}, "OK (primary, 2 replicas, 0 slots)"},
		{replicationResult{Replicas: 2, Lag: new(301.0)}, "! a replica is 301.0 s behind (threshold 300.0 s), which is normal only if it sets recovery_min_apply_delay"},
		{replicationResult{Replica: true, Streaming: true, Lag: new(0.0), Paused: true}, "! replay is paused on this replica, which shows older and older data: SELECT pg_wal_replay_resume() resumes it"},
		{replicationResult{Inactive: []inactiveSlot{{"s", "logical", "app"}}}, "! inactive slot s (logical), database app"},
		{replicationResult{Replica: true, Streaming: true}, "OK (replica, streaming, lag unknown)"},
		{replicationResult{Replica: true, Streaming: true, Lag: new(0.0)}, "OK (replica, streaming, lag 0)"},
		{replicationResult{Replica: true, Streaming: true, Lag: new(6.1)}, "OK (replica, streaming, lag 6.1 s)"},
		{replicationResult{Replica: true, Streaming: true, Lag: new(7200.0)}, "! replica is 7200.0 s behind its primary (threshold 300.0 s)"},
		{replicationResult{Replica: true, Streaming: true, Lag: new(3700.0), Delay: 3600}, "OK (replica, streaming, lag 3700.0 s)"},
		{replicationResult{Replica: true, Streaming: true, Lag: new(4000.0), Delay: 3600}, "! replica is 4000.0 s behind its primary (threshold 3900.0 s)"},
		{replicationResult{Replica: true, ReceiverErr: &pgconn.PgError{Code: "0A000"}}, "OK (replica, lag unknown, receiver state not available: 0A000)"},
		{bufferResult{Indexes: new(0.99)}, "OK (cache hit 99.0% indexes)"},
		{bufferResult{Tables: new(0.9)}, "! table cache hit 90.0% (below 95%)"},
		// The rate is compared as shown, and the share of a table is rounded down.
		{bufferResult{new(0.9496), new(0.9496), []culprit{{"s.t", 1, 3}}}, "OK (cache hit 95.0% tables, 95.0% indexes)"},
		{bufferResult{new(0.9494), new(0.9494), []culprit{{"s.t", 0.9957, 7828}, {"s.u", 0.29, 1}, {"s.v", 0.1, 0}}},
			"! table cache hit 94.9% (below 95%): s.t 99% of disk reads, 7.8k seq scans; s.u 29% of disk reads, 1 seq scan; s.v 10% of disk reads, 0 seq scans\n! index cache hit 94.9% (below 95%)"},
	} {
		test.Equal(t, body(tt.found.render), tt.want)
	}
}

func TestFailedSection(t *testing.T) {
	for want, err := range map[string]error{
		"! check failed: first line": errors.New("first line\nsecond line"),
		"skipped: 0A000":             &pgconn.PgError{Code: "0A000"},
		"skipped: not in Aurora":     fmt.Errorf("query: %w", &pgconn.PgError{Code: "0A000", Message: "not in Aurora"}),
	} {
		test.Equal(t, body(func(s *section) { s.fail(err) }), want)
	}
}

func TestReportWithinMaxBytes(t *testing.T) {
	sections := []section{{name: "index"}, {name: "connection"}, {name: "vacuum"}, {name: "sequence"}} // 16 bytes each
	const whole = "index        OK\nconnection   OK\nvacuum       OK\nsequence     OK\n"
	test.Equal(t, renderReport(sections, 64), whole)
	test.Equal(t, renderReport(sections, 63), "index        OK\nconnection   OK\n-- truncated (63-byte limit)\n")
}

func TestDuplicateIndexes(t *testing.T) {
	idx := func(name, cols string, change ...func(*indexInfo)) indexInfo {
		ix := indexInfo{Schema: "s", Table: "t", Name: name, Using: "btree", Columns: strings.Fields(cols), Valid: true}
		for _, c := range change {
			c(&ix)
		}
		return ix
	}
	unique := func(ix *indexInfo) { ix.Unique = true }
	primary := func(ix *indexInfo) { ix.Primary = true }
	invalid := func(ix *indexInfo) { ix.Valid = false }
	hash := func(ix *indexInfo) { ix.Using = "hash" }
	partial := func(ix *indexInfo) { ix.Pred = "(x > 0)" }
	include := func(cols string) func(*indexInfo) { return func(ix *indexInfo) { ix.Included = strings.Fields(cols) } }
	expr := func(e string) func(*indexInfo) { return func(ix *indexInfo) { ix.Exprs = e } }
	key := func(opts string) func(*indexInfo) { return func(ix *indexInfo) { ix.KeyOpts = []string{opts} } }
	for _, tt := range []struct {
		name string
		in   []indexInfo
		want string // "index>covering", in the order of the report
	}{
		{"prefix", []indexInfo{idx("a1", "a"), idx("a2", "a b")}, "a1>a2"},
		{"covered twice, reported once", []indexInfo{idx("a1", "a"), idx("a2", "a b"), idx("a3", "a c")}, "a1>a2"},
		{"not a prefix", []indexInfo{idx("b1", "b"), idx("a2", "a b")}, ""},
		{"same columns: the greater name", []indexInfo{idx("i1", "a"), idx("i2", "a")}, "i2>i1"},
		{"same columns: not the unique one", []indexInfo{idx("i1", "a b"), idx("u", "a b", unique)}, "i1>u"},
		{"same columns: not the primary key", []indexInfo{idx("i1", "a"), idx("pk", "a", primary)}, "i1>pk"},
		{"a unique index is needed", []indexInfo{idx("u", "a b", unique), idx("z", "a b c")}, ""},
		{"a primary key is needed", []indexInfo{idx("pk", "a", primary), idx("z", "a b")}, ""},
		{"an invalid index neither covers nor is covered", []indexInfo{idx("a1", "a"), idx("b", "a b", invalid), idx("c", "a", invalid)}, ""},
		{"other access method", []indexInfo{idx("a1", "a"), idx("h", "a b", hash)}, ""},
		{"other predicate", []indexInfo{idx("a1", "a"), idx("p", "a b", partial)}, ""},
		{"other expression", []indexInfo{idx("e1", "<expr>", expr("lower(x)")), idx("e2", "<expr> z", expr("other"))}, ""},
		{"same expression", []indexInfo{idx("e1", "<expr>", expr("lower(x)")), idx("e2", "<expr> z", expr("lower(x)"))}, "e1>e2"},
		{"same key options", []indexInfo{idx("k1", "a", key("1/0/0")), idx("k2", "a", key("1/0/0"))}, "k2>k1"},
		{"other operator class", []indexInfo{idx("k1", "a", key("2/0/0")), idx("k2", "a", key("1/0/0"))}, ""},
		{"other order", []indexInfo{idx("k1", "a", key("1/0/1")), idx("k2", "a", key("1/0/0"))}, ""},
		{"other collation", []indexInfo{idx("k1", "a", key("1/950/0")), idx("k2", "a", key("1/0/0"))}, ""},
		{"the INCLUDE columns make the better index", []indexInfo{idx("i1", "a"), idx("i2", "a", include("b"))}, "i1>i2"},
		{"INCLUDE columns held as keys", []indexInfo{idx("i1", "a", include("c b")), idx("i2", "a b", include("c"))}, "i1>i2"},
		{"other INCLUDE columns", []indexInfo{idx("i1", "a", include("b")), idx("i2", "a", include("c"))}, ""},
		{"a unique index without the INCLUDE columns", []indexInfo{idx("i1", "a", include("b")), idx("u", "a", unique)}, ""},
		{"same INCLUDE columns: the greater name", []indexInfo{idx("i1", "a", include("b c")), idx("i2", "a", include("c b"))}, "i2>i1"},
		{"sorted by columns", []indexInfo{idx("i1", "b"), idx("i2", "b"), idx("i3", "a"), idx("i4", "a")}, "i4>i3 i2>i1"},
	} {
		var got []string
		for _, d := range duplicateIndexes(tt.in) {
			got = append(got, d.Index.Name+">"+d.Covering.Name)
		}
		test.Equal(t, strings.Join(got, " "), tt.want, tt.name)
	}
}
