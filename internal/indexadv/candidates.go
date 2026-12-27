package indexadv

import (
	"cmp"
	"context"
	_ "embed"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/hypo"
	"github.com/a-lafon/postgres-steward-mcp/internal/safesql"
)

//go:embed columns.sql
var columnsSQL string

//go:embed existing.sql
var existingSQL string

// maxWidth is the widest candidate index (crystaldba max_index_width).
const maxWidth = 3

// table is a relation resolved against the catalog. Its exported fields, then those of column, are the columns of
// columns.sql, in the same order.
type table struct {
	OID      int64
	Kind     string // pg_class.relkind
	Schema   string
	Name     string
	Quoted   string // schema.name, quoted as needed
	Size     int64  // pg_total_relation_size
	Analyzed bool

	cols map[string]*column
}

// column is a column of a table, with its best use over the workload and where it first appears.
type column struct {
	Name, Quoted string
	Long         bool // a long text column, never indexed

	use     safesql.Use
	pos     int   // in the first query that uses it
	queries []int // the numbers of the queries that use it, in order
}

// plain reports whether the relation is a regular, partitioned or materialized table; nil is one that is not resolved.
func (t *table) plain() bool {
	return t != nil && (t.Kind == "r" || t.Kind == "p" || t.Kind == "m")
}

func (t *table) system() bool {
	return t != nil && (t.Schema == "pg_catalog" || t.Schema == "information_schema" || t.Schema == "pg_toast")
}

// relKey identifies a relation as the parser names it.
type relKey struct{ schema, name string }

// resolve looks up every named relation of the queries in the catalog, with its columns. A relation that does
// not exist is absent from the result.
func resolve(ctx context.Context, tx pgx.Tx, qs []*query) (map[relKey]*table, error) {
	var keys []relKey
	var schemas, names []string
	for _, q := range qs {
		for _, r := range q.rels {
			if k := (relKey{r.Schema, r.Name}); r.Name != "" && !slices.Contains(keys, k) {
				keys, schemas, names = append(keys, k), append(schemas, r.Schema), append(names, r.Name)
			}
		}
	}
	tables := map[relKey]*table{}
	if len(keys) == 0 {
		return tables, nil
	}
	rows, err := db.Select[struct {
		Ord int
		table
		column
	}](ctx, tx, columnsSQL, schemas, names)
	if err != nil {
		return nil, fmt.Errorf("resolve relations: %w", err)
	}
	byOID := map[int64]*table{} // a table named with and without its schema is one table
	for _, r := range rows {
		t := byOID[r.OID]
		if t == nil {
			t = &r.table
			t.cols = map[string]*column{}
			byOID[r.OID] = t
		}
		t.cols[r.column.Name] = &r.column
		tables[keys[r.Ord-1]] = t
	}
	return tables, nil
}

// bind attaches to each query its resolved tables and whether they tell the whole story, and drops the
// queries that only read system catalogs.
func bind(qs []*query, tables map[relKey]*table) (kept []*query) {
	for _, q := range qs {
		q.exact = true
		catalogOnly := true
		for _, r := range q.rels {
			t := tables[relKey{r.Schema, r.Name}]
			q.tables = append(q.tables, t)
			q.exact = q.exact && t.plain()
			catalogOnly = catalogOnly && t.system()
		}
		if !catalogOnly {
			kept = append(kept, q)
		}
	}
	return kept
}

// candidate is a btree index on one table.
type candidate struct {
	Table *table
	Cols  []string // their names, not quoted
	key   string
	// together is true when one query of the workload uses every column of the candidate, so that the index
	// can serve all its conditions at once.
	together bool
}

// index is the hypopg description of the candidate, which hypo parses as SQL identifiers.
func (c *candidate) index() hypo.Index {
	quoted := make([]string, len(c.Cols))
	for i, name := range c.Cols {
		quoted[i] = c.Table.cols[name].Quoted
	}
	return hypo.Index{Table: c.Table.Quoted, Columns: quoted}
}

// ddl is the CREATE INDEX statement of the candidate.
func (c *candidate) ddl() string {
	return "CREATE INDEX ON " + c.Table.Quoted + " (" + strings.Join(c.index().Columns, ", ") + ");"
}

// owner returns the one table of the reference's scope that has the column, or nil when it cannot get an index: it is
// a view or a system table. A subquery, CTE or function of the scope (an opaque RelRef) is skipped: the query is valid,
// so an unqualified column that a table of the scope has cannot also belong to another FROM item without being
// ambiguous.
func owner(ref safesql.ColumnRef, tables map[relKey]*table) *table {
	var found *table
	for _, r := range ref.Rels {
		t := tables[relKey{r.Schema, r.Name}]
		if t == nil || t.cols[ref.Column] == nil || t == found {
			continue
		}
		if found != nil {
			return nil // ambiguous
		}
		found = t
	}
	if !found.plain() || found.system() {
		return nil
	}
	return found
}

// collectUse reads the condition columns of the queries, notes their use and returns their tables.
func collectUse(qs []*query, tables map[relKey]*table) (used []*table, err error) {
	for _, q := range qs {
		refs, err := safesql.Refs(q.SQL)
		if err != nil {
			return nil, fmt.Errorf("read columns of Q%d: %w", q.n, err)
		}
		for _, ref := range refs {
			t := owner(ref, tables)
			if t == nil || t.cols[ref.Column].Long {
				continue
			}
			if !slices.Contains(used, t) {
				used = append(used, t)
			}
			c := t.cols[ref.Column]
			if c.queries == nil {
				c.use, c.pos = ref.Use, ref.Pos
			}
			c.use = min(c.use, ref.Use)
			c.queries = append(c.queries, q.n)
		}
	}
	return used, nil
}

// existingIndexes returns, per table OID, the column lists of its valid plain btree indexes.
func existingIndexes(ctx context.Context, tx pgx.Tx, tables []*table) (map[int64][][]string, error) {
	oids := make([]int64, len(tables))
	for i, t := range tables {
		oids[i] = t.OID
	}
	rows, err := tx.Query(ctx, existingSQL, oids)
	if err != nil {
		return nil, fmt.Errorf("read existing indexes: %w", err)
	}
	var oid int64
	var cols []string
	out := map[int64][][]string{}
	_, err = pgx.ForEachRow(rows, []any{&oid, &cols}, func() error {
		out[oid] = append(out[oid], slices.Clone(cols))
		return nil
	})
	return out, err
}

// candidates builds the candidate indexes of 1 to maxWidth used columns per table, with one column order per column
// set: best use, then first position in the workload. They come in evaluation order: table, width, column list.
// Candidates identical to an existing index are left out.
func candidates(tables []*table, existing map[int64][][]string) []*candidate {
	var out []*candidate
	for _, t := range tables {
		used := slices.DeleteFunc(slices.Collect(maps.Values(t.cols)), func(c *column) bool { return c.queries == nil })
		slices.SortFunc(used, func(a, b *column) int {
			return cmp.Or(cmp.Compare(a.use, b.use), cmp.Compare(a.queries[0], b.queries[0]), cmp.Compare(a.pos, b.pos))
		})
		sets := [][]string{nil}
		for _, c := range used {
			for _, set := range sets { // the sets without c
				if len(set) < maxWidth {
					sets = append(sets, append(slices.Clone(set), c.Name))
				}
			}
		}
		for _, set := range sets[1:] {
			if slices.ContainsFunc(existing[t.OID], func(cols []string) bool { return slices.Equal(cols, set) }) {
				continue
			}
			out = append(out, &candidate{Table: t, Cols: set, key: t.Quoted + "(" + strings.Join(set, ",") + ")", together: sharedQuery(t.cols, set)})
		}
	}
	slices.SortFunc(out, func(a, b *candidate) int {
		return cmp.Or(
			cmp.Compare(a.Table.Schema, b.Table.Schema),
			cmp.Compare(a.Table.Name, b.Table.Name),
			cmp.Compare(len(a.Cols), len(b.Cols)),
			slices.Compare(a.Cols, b.Cols),
		)
	})
	return out
}

// sharedQuery reports whether one query uses all the named columns.
func sharedQuery(cols map[string]*column, names []string) bool {
	for _, n := range cols[names[0]].queries {
		if !slices.ContainsFunc(names, func(name string) bool { return !slices.Contains(cols[name].queries, n) }) {
			return true
		}
	}
	return false
}
