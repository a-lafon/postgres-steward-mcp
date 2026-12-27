package db

import (
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// MaskedText is the query text pg_stat_statements returns, instead of the text, to a role lacking pg_read_all_stats.
const MaskedText = "<insufficient privilege>"

// RequireStatements returns an error that says what to run when pg_stat_statements is missing, or older than the
// version 1.minor whose columns tool reads. A server upgraded with pg_upgrade keeps the old version until ALTER
// EXTENSION ... UPDATE. A version that cannot be read is refused like an old one.
func (i Info) RequireStatements(tool string, minor int) error {
	v, ok := i.Extensions["pg_stat_statements"]
	if !ok {
		return errors.New("pg_stat_statements is not installed in this database: run CREATE EXTENSION pg_stat_statements; it also requires shared_preload_libraries = 'pg_stat_statements'")
	}
	if !AtLeast(v, 1, minor) {
		return fmt.Errorf("%s needs pg_stat_statements 1.%d or later (installed: %s): run ALTER EXTENSION pg_stat_statements UPDATE", tool, minor, v)
	}
	return nil
}

// StatementsError explains a failed read of pg_stat_statements: what to do when the library is not loaded, else err
// after the name of the read.
func StatementsError(read string, err error) error {
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok && pe.Code == "55000" && strings.Contains(pe.Message, "shared_preload_libraries") {
		return errors.New("pg_stat_statements is installed but not loaded: add it to shared_preload_libraries and restart PostgreSQL")
	}
	return fmt.Errorf("%s: %w", read, err)
}
