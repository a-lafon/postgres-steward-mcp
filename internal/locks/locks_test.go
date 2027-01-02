package locks

import (
	"fmt"
	"testing"
	"time"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testmcp"
)

const updateOrders = "UPDATE orders SET status = $1 WHERE id = $2"

func TestInputSchema(t *testing.T) {
	schema := testmcp.New(t, Register, testmcp.NoDB).Tools(t)[0].InputSchema
	test.Equal(t, schema, any(map[string]any{"type": "object", "properties": map[string]any{}}))
}

// wait is a row of the snapshot: blocked waits for blocking, whose transaction is seconds old, 0 for a hidden age.
func wait(blocked, blocking int32, seconds int) row {
	r := row{Blocked: blocked, Blocking: blocking, Lock: "transactionid ShareLock", Waiting: new("00:01:00"), Query: new(updateOrders), HasStats: true, Role: "pgdba_ro"}
	if seconds > 0 {
		r.State, r.TxAge, r.TxSeconds = new("active"), new(fmt.Sprint(seconds, "s")), new(float64(seconds))
	}
	return r
}

// snap is what read returns for these rows.
func snap(rows ...row) snapshot {
	return snapshot{rows: rows, chains: chains(rows), elapsed: 12 * time.Millisecond}
}

func TestChains(t *testing.T) {
	for _, tt := range []struct {
		name  string
		rows  []row
		roots []int32
		note  string
	}{
		{"one hop", []row{wait(4821, 4790, 0)}, []int32{4790}, "1 chain, root pid 4790, 1 session waiting"},
		{"three hops", []row{wait(4835, 4821, 0), wait(4821, 4790, 303)}, []int32{4790, 4790},
			"1 chain, root pid 4790, active for 303s, 2 sessions waiting"},
		{"longest held first, then the hidden ages by pid", []row{wait(2, 1, 12), wait(6, 5, 0), wait(4, 3, 0), wait(8, 7, 303)}, []int32{1, 5, 3, 7},
			"4 chains, root pid 7, active for 303s, 1 session waiting; root pid 1, active for 12s, 1 session waiting; root pid 3, 1 session waiting; root pid 5, 1 session waiting"},
		{"a session with two direct blockers counts once", []row{wait(3, 1, 0), wait(3, 2, 0), wait(2, 1, 0)}, []int32{1, 1, 1},
			"1 chain, root pid 1, 2 sessions waiting"},
		{"a prepared transaction", []row{wait(3, 0, 0)}, []int32{0},
			"1 chain, root pid 0 (a prepared transaction of pg_prepared_xacts, ended by COMMIT PREPARED or ROLLBACK PREPARED), 1 session waiting"},
		{"a session waiting for itself", []row{wait(1, 1, 5)}, []int32{1}, "1 chain, root pid 1, active for 5s, 1 session waiting"},
		// The walk stops at the last distinct blocker instead of looping. No row of a group names its root as the
		// blocker, so the state and age of the root come from the row of another group.
		{"cycle", []row{wait(1, 2, 300), wait(2, 3, 240), wait(3, 1, 180)}, []int32{3, 1, 2},
			"3 chains, root pid 2, active for 300s, 1 session waiting; root pid 3, active for 240s, 1 session waiting; root pid 1, active for 180s, 1 session waiting"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := snap(tt.rows...)
			var roots []int32
			for _, r := range s.rows {
				roots = append(roots, r.Root)
			}
			test.Equal(t, roots, tt.roots)
			test.Equal(t, chainNote(s.chains), "-- "+tt.note)
		})
	}
}

func render(t *testing.T, s snapshot, flags ...string) string {
	t.Helper()
	got, err := renderSnapshot(s, testmcp.Config(t, append(flags, testmcp.NoDB)...))
	test.NoErr(t, err)
	return got
}

const (
	lockHeader    = "blocked_pid,waiting,lock,blocking_pid,root_pid,blocking_state,tx_age,blocking_query\n"
	sessionHeader = "pid,user,application,state,tx_start,tx_age,query_age,wait_event,query\n"
)

func TestRender(t *testing.T) {
	second := wait(4835, 4790, 303)
	second.Lock = "relation AccessExclusiveLock on public.orders"
	s := snap(wait(4821, 4790, 303), second)
	s.sessions = []session{{PID: 4790, User: new("app"), Application: new("api"), State: new("idle in transaction"), TxStart: new("2026-03-02 10:09:00.123456+00"),
		TxAge: new("00:05:03"), QueryAge: new("00:05:02"), Wait: new("Client: ClientRead"), Query: new(updateOrders)}}
	const (
		chain    = "-- 1 chain, root pid 4790, active for 303s, 2 sessions waiting\n"
		first    = "4821,00:01:00,transactionid ShareLock,4790,4790,active,303s," + updateOrders + "\n"
		sessions = "-- open transactions, oldest first\n" + sessionHeader +
			"4790,app,api,idle in transaction,2026-03-02 10:09:00.123456+00,00:05:03,00:05:02,Client: ClientRead," + updateOrders + "\n-- 1 row, 12 ms\n"
		full = chain + lockHeader + first + "4835,00:01:00,relation AccessExclusiveLock on public.orders,4790,4790,active,303s," + updateOrders + "\n-- 2 rows, 12 ms\n" + sessions
	)
	test.Equal(t, render(t, s), full)
	test.Equal(t, render(t, s, "--max-rows=1"), chain+lockHeader+first+
		"-- 1 row, truncated (more than 1), 12 ms\n-- Refine with WHERE, LIMIT or an aggregate to see the rest.\n"+sessions)
	test.Contains(t, render(t, s, "--max-cell=16"), "UPDATE orders SE…[+27 chars]")

	// Lacking the role is not the same as losing data: a role that owns every session reads them whole.
	s.rows[0].HasStats = false
	test.Equal(t, render(t, s), full)
	const note = "-- session details hidden: grant pg_read_all_stats to pgdba_ro to read waits, states and query texts\n"
	for _, hide := range []func(*row){
		func(r *row) { r.Waiting = nil }, func(r *row) { r.State = nil }, func(r *row) { r.TxAge = nil }, func(r *row) { r.Query = nil },
	} {
		one := snap(wait(1, 2, 3))
		one.rows[0].HasStats = false
		hide(&one.rows[0])
		test.Contains(t, render(t, one), "\n"+note+lockHeader)
	}

	prepared := snap(wait(1, 0, 0)) // no grant shows the session that it does not have
	prepared.rows[0].HasStats = false
	test.Lacks(t, render(t, prepared), "session details hidden")

	hidden := session{PID: 1, Hidden: true, Role: "pgdba_ro"}
	test.Equal(t, render(t, snapshot{sessions: []session{hidden, hidden, hidden}}), "-- no lock wait in progress\n-- open transactions, oldest first\n"+
		"-- 3 sessions of other roles not listed: grant pg_read_all_stats to pgdba_ro to read their transactions\n"+sessionHeader+"-- 0 rows, 0.0 ms\n")
}

// The lock part leaves room to the open transactions, and its footer names the limit the user set. In a lock storm the
// note is capped: format.Render refuses a prefix it cannot fit, which would turn the worst incident into an error.
func TestRenderWithinMaxBytes(t *testing.T) {
	var behindOne, storm []row
	for i := range int32(1000) {
		behindOne = append(behindOne, wait(5000+i, 4790, 303))
		storm = append(storm, wait(10001+2*i, 10000+2*i, 303))
	}
	s := snap(behindOne...)
	s.sessions = make([]session, 50)
	s.sessions[0].PID = 4790
	got := render(t, s, "--max-bytes=1024")
	test.Contains(t, got, "truncated (1024-byte limit)", "\n4790,")
	noted := render(t, snap(storm...), "--max-bytes=1024")
	test.Contains(t, noted, "-- 1000 chains, root pid 10000,", "; +995 more\n")
	if len(got) > 1024 || len(noted) > 1024 {
		t.Errorf("%d and %d bytes, want 1024 at most:\n%s\n%s", len(got), len(noted), got, noted)
	}
}
