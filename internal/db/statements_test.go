package db

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

func TestRequireStatements(t *testing.T) {
	test.Err(t, Info{}.RequireStatements("a_tool", 9), "pg_stat_statements is not installed in this database: run CREATE EXTENSION pg_stat_statements;")
	for version, ok := range map[string]bool{
		"1.9": true, "1.10": true, "1.11": true, "2.0": true, "1.8": false, "1.7": false, "0.9": false, "1": false, "": false, "abc": false,
	} {
		err := Info{Extensions: map[string]string{"pg_stat_statements": version}}.RequireStatements("a_tool", 9)
		if ok {
			test.Equal(t, err, nil, version)
		} else {
			test.Err(t, err, "a_tool needs pg_stat_statements 1.9 or later (installed: "+version+"): run ALTER EXTENSION pg_stat_statements UPDATE")
		}
	}
}

func TestStatementsError(t *testing.T) {
	const notLoaded = "pg_stat_statements is installed but not loaded: add it to shared_preload_libraries and restart PostgreSQL"
	missing := &pgconn.PgError{Code: "55000", Message: `pg_stat_statements must be loaded via "shared_preload_libraries"`}
	for _, err := range []error{missing, fmt.Errorf("query: %w", missing)} {
		test.Equal(t, StatementsError("read it", err).Error(), notLoaded)
	}
	for _, err := range []error{
		&pgconn.PgError{Code: "55000", Message: "object not in prerequisite state"},
		&pgconn.PgError{Code: "42501", Message: "permission denied for shared_preload_libraries"},
		errors.New("connection reset"),
	} {
		got := StatementsError("read it", err)
		test.Equal(t, got.Error(), "read it: "+err.Error())
		test.Equal(t, errors.Is(got, err), true, "wraps the cause")
	}
}
