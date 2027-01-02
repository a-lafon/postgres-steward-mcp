package setup

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
)

const checkTimeout = 15 * time.Second

// checkSQL reads the server version, the role, the schemas the role may create objects in, the extensions the
// skills rely on, whether the role may read the pg_stat_statements view and use the schema of hypopg, and
// whether it holds the rights of pg_read_all_stats, which PostgreSQL 14 gives on membership alone.
// What the role reads and whether it may write to a table are read by the server's own role audit.
// Before PostgreSQL 15 every role may create in schema public unless that grant was revoked.
const checkSQL = `SELECT current_setting('server_version'), current_user,
  coalesce((SELECT array_agg(n.nspname::text ORDER BY n.nspname) FROM pg_namespace n
            WHERE n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg_toast%'
              AND n.nspname NOT LIKE 'pg_temp%' AND has_schema_privilege(n.oid, 'CREATE')), '{}'),
  EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pg_stat_statements'),
  EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'hypopg'),
  coalesce((SELECT n.nspname::text FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
            JOIN pg_class c ON c.relnamespace = n.oid AND c.relname = 'pg_stat_statements'
            WHERE e.extname = 'pg_stat_statements'
              AND NOT (has_schema_privilege(n.oid, 'USAGE') AND has_table_privilege(c.oid, 'SELECT'))), ''),
  coalesce((SELECT n.nspname::text FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
            WHERE e.extname = 'hypopg' AND NOT has_schema_privilege(n.oid, 'USAGE')), ''),
  pg_has_role('pg_read_all_stats', CASE WHEN current_setting('server_version_num')::int >= 150000 THEN 'USAGE' ELSE 'MEMBER' END)`

// report is what check found on the database.
type report struct {
	version, role      string
	canWrite           bool
	createIn           []string // schemas the role may create objects in
	statements, hypopg bool
	statementsHiddenIn string // schema of pg_stat_statements when the role cannot read the view
	hypopgHiddenIn     string // schema of hypopg when the role has no USAGE on it
	readAllStats       bool
	access             db.Access
	warnings           []string // the server's own role audit
	app                string   // the application_name of the server's sessions
	appGiven           bool     // the URI or PGAPPNAME names who runs the server
}

// check connects with dsn and reads the report, in a read-only transaction.
func check(ctx context.Context, dsn string) (report, error) {
	var r report
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	cc, err := pgx.ParseConfig(dsn)
	if err != nil {
		return r, fmt.Errorf("parse database URI: %w", err)
	}
	r.app, r.appGiven = db.ApplicationName(cc.RuntimeParams), cc.RuntimeParams["application_name"] != ""
	// Like the server, send no setting at connection time and keep no prepared statement: a transaction pooler refuses the
	// first and may give the second to another client.
	cc.RuntimeParams = map[string]string{"application_name": "postgres-steward-mcp setup"}
	cc.DefaultQueryExecMode = pgx.QueryExecModeExec
	conn, err := pgx.ConnectConfig(ctx, cc)
	if err != nil {
		return r, &db.ConnectError{Err: err}
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if err := db.CheckVersion(conn.PgConn().ParameterStatus("server_version")); err != nil {
		return r, err
	}
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return r, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := tx.QueryRow(ctx, checkSQL).Scan(&r.version, &r.role, &r.createIn, &r.statements, &r.hypopg, &r.statementsHiddenIn, &r.hypopgHiddenIn, &r.readAllStats); err != nil {
		return r, fmt.Errorf("check the role: %w", err)
	}
	if r.access, err = db.ReadAccess(ctx, tx); err != nil {
		return r, fmt.Errorf("check the role: %w", err)
	}
	if r.warnings, r.canWrite, err = db.AuditRole(ctx, tx); err != nil {
		return r, fmt.Errorf("check the role: %w", err)
	}
	return r, nil
}

func (s *session) printReport(r report) {
	warn := func(when bool, format string, args ...any) {
		if when {
			s.say("!", format, args...)
		}
	}
	s.say("✓", "Connected to PostgreSQL %s as %s", r.version, r.role)
	if len(r.createIn) > 0 {
		hint := ""
		if slices.Contains(r.createIn, "public") {
			hint = "; before PostgreSQL 15 every role can create in public, and REVOKE CREATE ON SCHEMA public FROM PUBLIC removes it"
		}
		s.say("!", "Role %s can create objects in schema %s%s", r.role, strings.Join(r.createIn, ", "), hint)
	} else if !r.canWrite {
		s.say("✓", "Role %s can only read", r.role)
	}
	mark, why := "✓", ""
	if r.access.Readable > 0 {
		mark = "!"
	}
	if r.access.ReadsAll {
		mark, why = "!", "; it reads every table, those created later too (superuser or pg_read_all_data)"
	}
	// The startup log's wording, after "role <r>: ", so that both count and name the tables the same way.
	s.say(mark, "Role %s %s%s", r.role, strings.TrimPrefix(r.access.String(), "role "+r.access.Role+": "), why)
	if w := r.access.UncountedWarning(); w != "" {
		s.say("!", "%s", w)
	}
	for _, w := range r.warnings {
		s.say("!", "%s", w)
	}
	warn(!r.readAllStats, "Role %s does not have pg_read_all_stats: the tools will hide the query texts and session details of other roles", r.role)
	hint := ""
	if !r.appGiven {
		hint = ", after the system account; add ?application_name=<name> to the URI to choose the name"
	}
	s.say("✓", "PostgreSQL will show the server's sessions as %s%s", r.app, hint)
	warn(!r.statements, "pg_stat_statements is not installed: get_top_queries and analyze_workload_indexes will not work (skills pg-index-audit and pg-slow-query lose part of their steps)")
	warn(r.statementsHiddenIn != "", "Role %s cannot read pg_stat_statements: get_top_queries and analyze_workload_indexes will not work; it needs USAGE on schema %s, which the script of postgres-steward-mcp role grants", r.role, r.statementsHiddenIn)
	warn(r.hypopgHiddenIn != "", "Role %s cannot use hypopg: hypothetical indexes and index advice will not work; it needs USAGE on schema %s, which the script of postgres-steward-mcp role grants", r.role, r.hypopgHiddenIn)
	warn(!r.hypopg, "hypopg is not installed: hypothetical indexes and index advice will not work (skills pg-slow-query and pg-index-audit lose part of their steps)")
}
