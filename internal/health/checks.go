package health

import (
	"context"
	_ "embed"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype/zeronull"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
)

var (
	//go:embed connection.sql
	connectionSQL string
	//go:embed wraparound.sql
	wraparoundSQL string
	//go:embed dead_rows.sql
	deadRowsSQL string
	//go:embed sequences.sql
	sequencesSQL string
	//go:embed sequences_unreadable.sql
	sequencesUnreadableSQL string
	//go:embed replication.sql
	replicationSQL string
	//go:embed wal_receiver.sql
	walReceiverSQL string
	//go:embed buffer.sql
	bufferSQL string
	//go:embed constraints.sql
	constraintsSQL string
)

// read is db.Select with an error that starts with what.
func read[T any](ctx context.Context, tx pgx.Tx, what, sql string, args ...any) ([]T, error) {
	rows, err := db.Select[T](ctx, tx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return rows, nil
}

// readRow is read for a statement that returns one row.
func readRow[T any](ctx context.Context, tx pgx.Tx, what, sql string) (T, error) {
	rows, _ := tx.Query(ctx, sql) // CollectExactlyOneRow returns its error too
	row, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[T])
	if err != nil {
		return row, fmt.Errorf("%s: %w", what, err)
	}
	return row, nil
}

// connectionResult holds the cluster-wide session counts.
type connectionResult struct {
	Total, Limit, IdleInTx int64 // Limit: client sessions open to a role without special rights
	Hidden                 int64 // sessions whose state the role may not read
	Role                   string
}

func checkConnection(ctx context.Context, tx pgx.Tx) (result, error) {
	return readRow[connectionResult](ctx, tx, "count connections", connectionSQL)
}

type wraparoundTable struct {
	Schema, Table string
	Left          int64
}

type deadRowsTable struct {
	Schema, Table string
	Dead, Live    int64
	LastVacuum    *time.Time // nil when no vacuum was recorded since Since
	Since         time.Time  // start of the statistics window
}

// vacuumResult is what the vacuum check found.
type vacuumResult struct {
	Wraparound []wraparoundTable // fewest transactions left first
	Dead       []deadRowsTable   // most dead rows first
}

func checkVacuum(ctx context.Context, tx pgx.Tx) (result, error) {
	wraparound, err := read[wraparoundTable](ctx, tx, "wraparound", wraparoundSQL, xidMax, xidThreshold)
	if err != nil {
		return nil, err
	}
	dead, err := read[deadRowsTable](ctx, tx, "dead rows", deadRowsSQL, deadMinRows, deadMinRatio)
	return vacuumResult{wraparound, dead}, err
}

type sequenceUse struct {
	Schema, Name, DataType            string
	OwnerSchema, OwnerTable, OwnerCol string  // empty when the sequence has no owner
	Used                              float64 // 0-1 fraction of the range
	Left                              float64 // negative when the owning column cannot hold the last value
}

// sequenceResult is what the sequence check found.
type sequenceResult struct {
	Unreadable int64 // sequences the role may not read
	Role       string
	Readable   int           `db:"-"` // sequences the role can read
	Over       []sequenceUse `db:"-"` // above seqThreshold, fewest values left first
}

func checkSequence(ctx context.Context, tx pgx.Tx) (result, error) {
	all, err := read[sequenceUse](ctx, tx, "list sequences", sequencesSQL)
	if err != nil {
		return nil, err
	}
	res, err := readRow[sequenceResult](ctx, tx, "count unreadable sequences", sequencesUnreadableSQL)
	res.Readable = len(all)
	res.Over = slices.DeleteFunc(all, func(s sequenceUse) bool { return s.Used <= seqThreshold })
	return res, err
}

type inactiveSlot struct{ Name, Type, Database zeronull.Text } // Database is "" for a physical slot

// replicationResult is what the replication check found.
type replicationResult struct {
	Replica         bool
	Streaming       bool     // replica only: the WAL receiver is streaming
	Paused          bool     // replica only: someone paused the replay
	Lag             *float64 // seconds, of the replica furthest behind on a primary; nil when unknown
	Delay           float64  // recovery_min_apply_delay, the lag in seconds that was asked for
	Replicas, Slots int64
	Inactive        []inactiveSlot
	ReceiverErr     error // replica only: why the receiver state could not be read; Streaming and Paused are then unknown
}

func checkReplication(ctx context.Context, tx pgx.Tx) (result, error) {
	var res replicationResult
	var slot inactiveSlot // empty when there is none
	// ForEachRow returns the error of Query too.
	rows, _ := tx.Query(ctx, replicationSQL)
	_, err := pgx.ForEachRow(rows, []any{&res.Replica, &res.Replicas, &res.Slots, &res.Lag, &res.Delay, &slot.Name, &slot.Type, &slot.Database}, func() error {
		if slot.Name != "" {
			res.Inactive = append(res.Inactive, slot)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("replication state: %w", err)
	}
	// The receiver state runs under its own savepoint: Aurora refuses it, and the rest of the check still stands.
	if res.Replica {
		res.ReceiverErr = savepoint(ctx, tx, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, walReceiverSQL).Scan(&res.Streaming, &res.Paused)
		})
	}
	return res, ctx.Err() // a cancelled call is no failure of the receiver
}

// bufferResult holds the cache hit rates as 0-1 fractions (nil when nothing was read yet) and the tables that
// account for most heap reads.
type bufferResult struct {
	Tables, Indexes *float64
	Culprits        []culprit
}

// culprit is a table (or the root of a partition tree) with its share of all heap reads, as a 0-1 fraction.
type culprit struct {
	Table    string  `json:"table"`
	Share    float64 `json:"share"`
	SeqScans int64   `json:"seq_scans"`
}

func checkBuffer(ctx context.Context, tx pgx.Tx) (result, error) {
	return readRow[bufferResult](ctx, tx, "cache hit rates", bufferSQL)
}

type invalidConstraint struct {
	Schema, Table, Name string
	RefSchema, RefTable zeronull.Text // "" unless a foreign key
}

// constraintResult lists the constraints that are NOT VALID.
type constraintResult []invalidConstraint

func checkConstraint(ctx context.Context, tx pgx.Tx) (result, error) {
	invalid, err := read[invalidConstraint](ctx, tx, "list constraints", constraintsSQL)
	return constraintResult(invalid), err
}
