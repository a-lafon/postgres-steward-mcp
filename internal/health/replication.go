package health

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/jackc/pgx/v5"
)

//go:embed replication.sql
var replicationSQL string

//go:embed wal_receiver.sql
var walReceiverSQL string

type inactiveSlot struct {
	Name, Type, Database string // Database is empty for physical slots
}

// replicationResult is what the replication check found.
type replicationResult struct {
	Replica   bool
	Streaming bool     // replica only: the WAL receiver is streaming
	Lag       *float64 // replica only, seconds; nil when unknown
	Replicas  int64
	Slots     int64
	Inactive  []inactiveSlot

	ReceiverErr error // replica only: why the receiver state could not be read; Streaming is then unknown
}

func checkReplication(ctx context.Context, tx pgx.Tx) (result, error) {
	rows, err := tx.Query(ctx, replicationSQL)
	if err != nil {
		return nil, fmt.Errorf("replication state: %w", err)
	}
	defer rows.Close()
	var res replicationResult
	for rows.Next() {
		var name, typ, database *string
		if err := rows.Scan(&res.Replica, &res.Replicas, &res.Slots, &res.Lag, &name, &typ, &database); err != nil {
			return nil, fmt.Errorf("replication state: %w", err)
		}
		if name != nil {
			s := inactiveSlot{Name: *name}
			if typ != nil {
				s.Type = *typ
			}
			if database != nil {
				s.Database = *database
			}
			res.Inactive = append(res.Inactive, s)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("replication state: %w", err)
	}
	// The receiver state runs under its own savepoint: Aurora refuses it, and the rest of the check still stands.
	if res.Replica {
		if _, err := runOne(ctx, tx, check{"receiver", func(ctx context.Context, tx pgx.Tx) (result, error) {
			return nil, tx.QueryRow(ctx, walReceiverSQL).Scan(&res.Streaming)
		}}); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			res.ReceiverErr = err
		}
	}
	return res, nil
}
