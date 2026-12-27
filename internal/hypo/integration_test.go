//go:build integration

package hypo

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/server"
	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testmcp"
	"github.com/a-lafon/postgres-steward-mcp/internal/testpg"
)

// inTx runs fn in a read-only transaction of the server, as a tool does.
func inTx(t *testing.T, dsn string, fn func(ctx context.Context, tx pgx.Tx)) {
	t.Helper()
	d := testmcp.New(t, func(*server.Registry) {}, dsn).Reg.DB()
	test.NoErr(t, d.ReadOnly(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
		fn(ctx, tx)
		return nil
	}))
}

// checkClean reports the hypothetical indexes and the prepared statements that a call left to the next one.
func checkClean(t *testing.T, tx pgx.Tx, after string) {
	t.Helper()
	const left = "SELECT (SELECT count(*) FROM hypopg_list_indexes) || ' ' || (SELECT count(*) FROM pg_prepared_statements WHERE name = 'steward_explain')"
	test.Equal(t, testpg.Get[string](t, tx, left), "0 0", "indexes and statements left after ", after)
}

// The calls share a transaction, which a call that fails leaves usable, and none sees what the one before created.
func TestExplain(t *testing.T) {
	const (
		byAccount = "SELECT * FROM events WHERE account_id = 42"
		byParam   = "SELECT * FROM events WHERE account_id = $1 ORDER BY created_at LIMIT $2"
		seqScan   = `"Node Type":"Seq Scan",.*"Schema":"public","Relation Name":"events",.*"Filter":"\(events.account_id = (42|\$1)\)"`
		indexScan = `"Index Name":"\\u003c\d+\\u003ebtree_events_account_id"`
	)
	on := func(table string) []Index { return []Index{{Table: table, Columns: []string{"account_id"}}} }
	inTx(t, testpg.RO(t), func(ctx context.Context, tx pgx.Tx) {
		for _, tt := range []struct {
			query string
			idxs  []Index
			want  string // matches the plan, as JSON, or the error
		}{
			{byAccount, on("events"), indexScan},
			{byAccount, nil, seqScan},
			{byAccount, on("nope"), `^create hypothetical index: ERROR: .*"nope" does not exist`},
			{"SELEC 1", on("events"), "syntax error"},
			{"SELECT nme FROM events", nil, `column "nme" does not exist`},
			// A parameter gets a generic plan. A NULL in its place would be folded into a plan that reads nothing.
			{byParam, nil, seqScan},
			{byParam, on("events"), indexScan},
			{"SELECT nme FROM events WHERE account_id = $1", on("events"), `^prepare: ERROR: column "nme" does not exist`},
			{byAccount, on("events"), indexScan},
		} {
			n, tot, err := ExplainWithTotals(ctx, tx, tt.query, tt.idxs, false)
			if err != nil {
				test.Match(t, err.Error(), tt.want)
			} else {
				plan, err := json.Marshal(n)
				test.NoErr(t, err)
				test.Match(t, string(plan), tt.want)
				test.Equal(t, len(tot.HypoIndexNames), len(tt.idxs), "names of the indexes")
			}
			checkClean(t, tx, tt.query)
		}
		text, err := ExplainText(ctx, tx, byAccount, nil, true)
		test.NoErr(t, err)
		test.Match(t, text, `Seq Scan on public.events .* \(actual time=`, `^ *Buffers: `, `^Execution Time: `)
	})
}

// A call whose context is canceled after the hypothetical index exists must still reset hypopg on its own
// connection: behind a transaction pooler the pool's release hook may run on another server connection.
func TestResetOnCanceledContext(t *testing.T) {
	for name, dsn := range map[string]string{"direct": testpg.RO(t), "pgbouncer": testpg.Bouncer(t)} {
		inTx(t, dsn, func(ctx context.Context, tx pgx.Tx) {
			ctx, cancel := context.WithCancel(ctx)
			err := session(ctx, tx, true, func(ctx context.Context, tx pgx.Tx) error {
				testpg.Exec(t, tx, "SELECT hypopg_create_index('CREATE INDEX ON events (account_id)')")
				cancel()
				return ctx.Err()
			})
			test.Err(t, err, "context canceled")
			checkClean(t, tx, name)
		})
	}
}

func TestSize(t *testing.T) {
	inTx(t, testpg.RO(t), func(ctx context.Context, tx pgx.Tx) {
		size, err := Size(ctx, tx, Index{Table: "public.events", Columns: []string{"account_id"}})
		test.NoErr(t, err)
		if size < 1<<20 {
			t.Errorf("an index on 200,000 rows takes %d bytes", size)
		}
		checkClean(t, tx, "Size")
		_, err = Size(ctx, tx, Index{Table: "events"})
		test.Err(t, err, "columns must not be empty")
	})
}
