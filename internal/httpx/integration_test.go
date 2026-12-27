//go:build integration

package httpx

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testpg"
)

// Each of 50 clients at once gets its own answer, through the 5 sessions of the pool.
func TestFiftyConcurrentCalls(t *testing.T) {
	url, _ := start(t.Context(), t, func(ctx context.Context, d *db.DB, n int) (echo string, err error) {
		err = d.ReadOnly(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, "SELECT $1::int::text FROM pg_sleep(0.02)", n).Scan(&echo)
		})
		return echo, err
	}, "--transport=streamable-http", testpg.RO(t)+"&application_name=fifty")
	var wg sync.WaitGroup
	for n := range 50 {
		wg.Go(func() {
			echo, _ := connect(t, url+"/mcp", "").Call(t, "t", map[string]int{"n": n})
			test.Equal(t, echo, fmt.Sprint(n))
		})
	}
	wg.Wait()
	const sessions = "SELECT count(*) FROM pg_stat_activity WHERE application_name = 'postgres-steward-mcp/fifty'"
	test.Equal(t, testpg.Get[int](t, testpg.Conn(t, testpg.Admin(t)), sessions), 5, "sessions")
}
