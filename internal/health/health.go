// Package health implements the analyze_db_health tool: seven independent checks (index, connection, vacuum,
// sequence, replication, buffer, constraint) whose findings are rendered as a compact "problems only" report.
package health

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/server"
)

// Thresholds, several of them taken from crystaldba/postgres-mcp 0.3.0. They are variables so that integration tests can
// lower them: the bloat and wraparound traps are too costly to build for real.
var (
	bloatMinBytes      int64 = 104857600
	unusedMaxScans     int64 = 50
	maxConnectionsUsed       = 0.80
	maxIdleInTx        int64 = 100
	xidMax             int64 = 2146483648
	xidThreshold       int64 = 500000000 // VACUUM drops its other work to hurry, vacuum_failsafe_age, at about 550 million
	deadMinRows        int64 = 10000
	deadMinRatio             = 0.20
	seqThreshold             = 0.90
	cacheHitThreshold        = 0.95
	maxLag                   = 5 * time.Minute
)

const toolDescription = `Analyzes database health. health_type is one check, a comma-separated list of them, or all (the default):
- index - invalid, duplicate, bloated (btree, 100 MB wasted or more) and rarely used indexes
- connection - connection count and utilization
- vacuum - transaction id wraparound and dead rows
- sequence - sequences near their maximum value
- replication - lag and slots
- buffer - cache hit rates for indexes and tables
- constraint - invalid constraints`

const inputSchema = `{"type":"object","properties":{"health_type":{"type":"string","default":"all",` +
	`"description":"` + validTypes + `, or several separated by commas."}}}`

// readOnlyRunner is the only database capability the checks need: they never write, whatever the access mode.
type readOnlyRunner interface {
	ReadOnly(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error
}

// result is what one check found; render writes it into the section of the check.
type result interface{ render(s *section) }

// check is one health check. The slice order of allChecks is the order of the report.
type check struct {
	name string
	run  func(ctx context.Context, tx pgx.Tx) (result, error)
}

var allChecks = []check{
	{"index", checkIndex},
	{"connection", checkConnection},
	{"vacuum", checkVacuum},
	{"sequence", checkSequence},
	{"replication", checkReplication},
	{"buffer", checkBuffer},
	{"constraint", checkConstraint},
}

const validTypes = "all, buffer, connection, constraint, index, replication, sequence, vacuum"

// parseTypes returns the checks selected by raw, in report order. Any invalid or empty token rejects the whole input.
func parseTypes(raw string) ([]check, error) {
	picked := strings.Split(strings.ToLower(raw), ",")
	for i, name := range picked {
		picked[i] = strings.TrimSpace(name)
		if !slices.Contains(strings.Split(validTypes, ", "), picked[i]) {
			return nil, fmt.Errorf(`invalid health_type "%s": valid values are %s`, raw, validTypes)
		}
	}
	var sel []check
	for _, c := range allChecks {
		if slices.Contains(picked, "all") || slices.Contains(picked, c.name) {
			sel = append(sel, c)
		}
	}
	return sel, nil
}

// runChecks runs the checks in one read-only transaction, each under its own savepoint, so that a failing check
// is reported in its own section and does not hide the others. replica is db.ReplicaNote.
func runChecks(ctx context.Context, run readOnlyRunner, checks []check) (replica string, sections []section, err error) {
	err = run.ReadOnly(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if replica, err = db.ReplicaNote(ctx, tx); err != nil {
			return err
		}
		for _, c := range checks {
			s := section{name: c.name}
			var found result
			err := savepoint(ctx, tx, func(tx pgx.Tx) (err error) {
				found, err = c.run(ctx, tx)
				return err
			})
			switch {
			case err == nil:
				found.render(&s)
			case ctx.Err() != nil:
				return ctx.Err()
			default:
				s.fail(err)
			}
			sections = append(sections, s)
		}
		return nil
	})
	if err != nil {
		return "", nil, fmt.Errorf("analyze db health: %w", err)
	}
	return replica, sections, nil
}

// savepoint runs fn in a savepoint: released on success, rolled back on failure.
func savepoint(ctx context.Context, tx pgx.Tx, fn func(tx pgx.Tx) error) error {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	if err := fn(sp); err != nil {
		_ = sp.Rollback(context.WithoutCancel(ctx))
		return err
	}
	return sp.Commit(ctx)
}

// fail reports err, reduced to its first line, as the only problem of the section. A check the server does not
// implement (a managed fork such as Aurora answers 0A000 feature_not_supported) is skipped instead: it is no finding
// of this database, and listing it with the problems makes a false alert.
func (s *section) fail(err error) {
	msg, code := errText(err)
	if code == "0A000" {
		s.lines = []string{"skipped: " + cmp.Or(msg, code)}
		return
	}
	s.add("check failed: %s", msg)
}

// errText is the first line of err's message, the server's message for a PostgreSQL error, with its SQLSTATE.
func errText(err error) (msg, code string) {
	msg = err.Error()
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok {
		msg, code = pe.Message, pe.Code
	}
	msg, _, _ = strings.Cut(msg, "\n")
	return msg, code
}

type args struct {
	HealthType *string `json:"health_type"`
}

// Register adds the tool analyze_db_health to r.
func Register(r *server.Registry) {
	r.Add(server.Tool{
		Group:       "health",
		Name:        "analyze_db_health",
		Title:       "Database health",
		Description: toolDescription,
		Schema:      inputSchema,
		Handler: server.Handle(func(ctx context.Context, in args) (string, error) {
			types := "all"
			if in.HealthType != nil {
				types = *in.HealthType
			}
			checks, err := parseTypes(types)
			if err != nil {
				return "", err
			}
			replica, sections, err := runChecks(ctx, r.DB(), checks)
			if err != nil {
				return "", err
			}
			return replica + renderReport(sections, r.Config().MaxBytes-len(replica)), nil
		}),
	})
}
