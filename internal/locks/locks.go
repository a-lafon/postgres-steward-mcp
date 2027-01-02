// Package locks implements the analyze_locks tool: one snapshot of the lock waits in progress, read from
// pg_locks and pg_stat_activity, with the transitive root of each blocking chain resolved in Go.
package locks

import (
	"cmp"
	"context"
	_ "embed"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/safesql"
	"github.com/a-lafon/postgres-steward-mcp/internal/server"
)

//go:embed locks.sql
var locksSQL string

//go:embed transactions.sql
var transactionsSQL string

const toolDescription = "Reports the lock waits in progress: which sessions are blocked, which sessions block them, " +
	"through how many hops, on which lock and for how long, then the open transactions of the database, oldest " +
	"first, each with its pid and tx_start, which together name one transaction, and with literals and comments " +
	"erased from their queries. Read-only diagnosis of a single snapshot: it " +
	"never cancels or terminates anything."

// Register adds the tool analyze_locks to r.
func Register(r *server.Registry) {
	r.Add(server.Tool{
		Group:       "locks",
		Name:        "analyze_locks",
		Title:       "Lock waits",
		Description: toolDescription,
		Schema:      `{"type":"object","properties":{}}`,
		Handler: server.Handle(func(ctx context.Context, _ struct{}) (string, error) {
			s, err := read(ctx, r.DB())
			if err != nil {
				return "", err
			}
			return renderSnapshot(s, r.Config())
		}),
	})
}

// readOnlyRunner is the only database capability the tool needs: it never writes, whatever the access mode.
type readOnlyRunner interface {
	ReadOnly(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error
}

// row is a row of locks.sql: a session waiting on a lock and a session directly blocking it. A nil pointer is a
// detail of pg_stat_activity the role may not read.
type row struct {
	Blocked             int32
	Waiting             *string
	Lock                string
	Blocking            int32
	State, TxAge, Query *string // of the blocking session
	HasStats            bool
	Role                string
	TxSeconds           *float64 // TxAge, for ordering only
	Root                int32    `db:"-"` // the head of the chain, resolved in Go
}

// session is a row of transactions.sql: a session of the current database with an open transaction, or, when Hidden,
// a session of another role whose transaction the role may not read.
type session struct {
	PID                                                             int32
	User, Application, State, TxStart, TxAge, QueryAge, Wait, Query *string
	Hidden                                                          bool
	Role                                                            string
}

// chain is one blocking chain: a row that names its root as the blocker, and the distinct sessions waiting behind it.
type chain struct {
	row
	waiting int
}

// snapshot is the computed result of one call.
type snapshot struct {
	rows     []row // longest wait first
	chains   []chain
	sessions []session // oldest transaction first
	replica  string    // db.ReplicaNote
	elapsed  time.Duration
}

func read(ctx context.Context, run readOnlyRunner) (s snapshot, err error) {
	start := time.Now()
	err = run.ReadOnly(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if s.rows, err = db.Select[row](ctx, tx, locksSQL); err != nil {
			return err
		}
		// pg_stat_activity is read once per transaction, so both parts show the same moment.
		if s.sessions, err = db.Select[session](ctx, tx, transactionsSQL); err != nil {
			return err
		}
		s.replica, err = db.ReplicaNote(ctx, tx)
		return err
	})
	if err != nil {
		return s, fmt.Errorf("analyze locks: %w", err)
	}
	for _, r := range s.rows {
		eraseLiterals(r.Query)
	}
	for _, x := range s.sessions {
		eraseLiterals(x.Query)
	}
	s.chains = chains(s.rows)
	s.elapsed = time.Since(start)
	return s, nil
}

func eraseLiterals(query *string) {
	if query != nil {
		*query = safesql.EraseLiterals(*query)
	}
}

// chains fills the Root of each row, the first session up the chain that is not itself waiting, and groups the rows by
// root, longest-held transaction first.
func chains(rows []row) []chain {
	blocker := map[int32]int32{} // the first blocker of each waiting session
	details := map[int32]row{}   // a row with the details of each blocker: in a cycle, it is in another group
	for _, r := range rows {
		if _, ok := blocker[r.Blocked]; !ok {
			blocker[r.Blocked] = r.Blocking
		}
		if _, ok := details[r.Blocking]; !ok {
			details[r.Blocking] = r
		}
	}
	waiting := map[int32]map[int32]bool{} // the sessions behind each root: one with two blockers counts once
	for i := range rows {
		r := &rows[i]
		r.Root = r.Blocking
		// visited stops a cycle at the last distinct blocker, so that the row is still reported.
		visited := map[int32]bool{r.Blocked: true, r.Root: true}
		for next, ok := blocker[r.Root]; ok && !visited[next]; next, ok = blocker[r.Root] {
			visited[next] = true
			r.Root = next
		}
		if waiting[r.Root] == nil {
			waiting[r.Root] = map[int32]bool{}
		}
		waiting[r.Root][r.Blocked] = true
	}
	var out []chain
	for root, sessions := range waiting {
		out = append(out, chain{details[root], len(sessions)})
	}
	slices.SortFunc(out, func(a, b chain) int {
		return cmp.Or(cmp.Compare(b.age(), a.age()), cmp.Compare(a.Blocking, b.Blocking))
	})
	return out
}

// age sorts a chain whose age is hidden last.
func (c chain) age() float64 {
	if c.TxSeconds == nil {
		return math.Inf(-1)
	}
	return *c.TxSeconds
}
