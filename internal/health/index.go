package health

import (
	"context"
	_ "embed"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
)

//go:embed indexes.sql
var indexesSQL string

//go:embed index_bloat.sql
var indexBloatSQL string

//go:embed index_unestimated.sql
var indexUnestimatedSQL string

//go:embed unused_indexes.sql
var unusedIndexesSQL string

// indexInfo is one index of a user schema, as listed by indexes.sql.
type indexInfo struct {
	Schema, Table, Name, Using string
	Columns, KeyOpts           []string // KeyOpts: per key column, operator class/collation/options
	Unique, Primary, Valid     bool
	Exprs, Pred                string
	Root                       string // schema.name of the partition tree root, empty outside a partition tree
}

// dupPair is an index that another index of the same table makes unnecessary.
type dupPair struct{ Index, Covering indexInfo }

type bloatedIndex struct {
	Schema, Table, Name string
	Wasted, Size        int64
}

type unusedIndex struct {
	Schema, Name string
	Size, Scans  int64
	Table, Root  string    // Root as in indexInfo
	Since        time.Time // start of the window Scans counts over, the same for every index
	Days         int       // whole days from Since to the check, by the database clock
}

// indexResult is what the index check found.
type indexResult struct {
	Invalid    []indexInfo
	Duplicates []dupPair
	Bloated    []bloatedIndex
	Unused     []unusedIndex // largest first

	Large int64 // btree indexes above the bloat threshold, the only ones the bloat check looks at

	// Those of Large whose bloat could not be estimated: a key column whose statistics the role may not read, or that
	// has none, or an expression in their keys.
	Unreadable, Unanalysed, Expression int64
	Role                               string

	BloatErr error // why the bloat estimate failed; the other findings stand
}

func checkIndex(ctx context.Context, tx pgx.Tx) (result, error) {
	indexes, err := read[indexInfo](ctx, tx, "list indexes", indexesSQL)
	if err != nil {
		return nil, err
	}
	res := indexResult{Duplicates: duplicateIndexes(indexes)}
	res.Invalid = slices.DeleteFunc(indexes, func(ix indexInfo) bool { return ix.Valid })
	// The bloat estimate runs under its own savepoint: its failure is reported with the other findings, not instead.
	res.BloatErr = savepoint(ctx, tx, func(tx pgx.Tx) (err error) {
		if res.Bloated, err = db.Select[bloatedIndex](ctx, tx, indexBloatSQL, bloatMinBytes); err != nil {
			return err
		}
		return tx.QueryRow(ctx, indexUnestimatedSQL, bloatMinBytes).Scan(&res.Large, &res.Unreadable, &res.Unanalysed, &res.Role, &res.Expression)
	})
	res.Unused, err = read[unusedIndex](ctx, tx, "unused indexes", unusedIndexesSQL, unusedMaxScans)
	return res, err
}

// duplicateIndexes applies crystaldba's algorithm: a valid, non-unique, non-primary index is unneeded when another
// valid index of the same table has the same access method, expressions and predicate and starts with the same
// columns, operator classes, collations and sort options. When both have the same columns, the one with the
// greater name is the unneeded one, unless the other is unique or primary.
func duplicateIndexes(indexes []indexInfo) []dupPair {
	type table struct{ schema, name string }
	byTable := map[table][]indexInfo{}
	for _, ix := range indexes {
		t := table{ix.Schema, ix.Table}
		byTable[t] = append(byTable[t], ix)
	}
	var out []dupPair
	for _, ix := range indexes {
		if !ix.Valid || ix.Primary || ix.Unique {
			continue
		}
		for _, cov := range byTable[table{ix.Schema, ix.Table}] {
			if !cov.Valid || cov.Name == ix.Name || cov.Using != ix.Using || cov.Exprs != ix.Exprs || cov.Pred != ix.Pred ||
				!hasPrefix(cov.Columns, ix.Columns) || !hasPrefix(cov.KeyOpts, ix.KeyOpts) {
				continue
			}
			if len(cov.Columns) != len(ix.Columns) || ix.Name > cov.Name || cov.Primary || cov.Unique {
				out = append(out, dupPair{ix, cov})
				break
			}
		}
	}
	key := func(d dupPair) string {
		return d.Index.Schema + "\x00" + d.Index.Table + "\x00" + strings.Join(d.Index.Columns, "\x00") + "\x00" + d.Index.Name
	}
	slices.SortStableFunc(out, func(a, b dupPair) int { return strings.Compare(key(a), key(b)) })
	return out
}

func hasPrefix(s, prefix []string) bool {
	return len(s) >= len(prefix) && slices.Equal(s[:len(prefix)], prefix)
}
