//go:build integration

package db

import (
	"context"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testpg"
)

// BenchmarkCall measures one ReadOnly call: acquire, begin, settings, SELECT 1, rollback, release hook.
func BenchmarkCall(b *testing.B) {
	d := open(b, testpg.RO(b))
	read[int](b, d, "SELECT 1")
	for b.Loop() {
		test.NoErr(b, d.ReadOnly(context.Background(), stmt("SELECT 1")))
	}
}

// BenchmarkRelease measures the release hook alone: hypopg_reset when it is installed, then DISCARD ALL.
func BenchmarkRelease(b *testing.B) {
	d := open(b, testpg.RO(b))
	c, err := d.pool.Acquire(context.Background())
	test.NoErr(b, err)
	defer c.Release()
	for b.Loop() {
		if !d.afterRelease(c.Conn()) {
			b.Fatal("release hook failed")
		}
	}
}
