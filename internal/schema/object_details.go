package schema

import (
	"cmp"
	"context"
	_ "embed"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype/zeronull"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
)

var (
	//go:embed details_relation.sql
	detailsRelationSQL string
	//go:embed details_columns.sql
	detailsColumnsSQL string
	//go:embed details_constraints.sql
	detailsConstraintsSQL string
	//go:embed details_indexes.sql
	detailsIndexesSQL string
	//go:embed details_referenced_by.sql
	detailsReferencedBySQL string
	//go:embed details_triggers.sql
	detailsTriggersSQL string
	//go:embed details_partitions.sql
	detailsPartitionsSQL string
	//go:embed details_sequence.sql
	detailsSequenceSQL string
	//go:embed details_extension.sql
	detailsExtensionSQL string
)

// relation is the pg_class row of the object, with its sizes and, for views, its definition. Here and below, a
// zeronull.Text is "" for a NULL.
type relation struct {
	OID                      uint32
	Kind                     string // relkind
	Rows                     *int64 // nil when never analyzed
	TableSize, IndexSize     int64
	Comment, PartitionKey    zeronull.Text
	ParentSchema, ParentName zeronull.Text
	Bound, Definition        zeronull.Text
}

type column struct {
	Name, Type          string
	NotNull             bool
	Identity, Generated string // attidentity and attgenerated; empty when not applicable
	Default, Comment    zeronull.Text
}

type constraint struct {
	Name, Type, Def     string // Type is the contype: p, f, c or x
	Columns             []string
	RefSchema, RefTable zeronull.Text
	RefColumns          []string
	OnDelete, OnUpdate  string
}

type index struct {
	Name, Def              string
	Primary, Unique, Valid bool
}

type reference struct {
	Schema, Table string
	Columns       []string
}

type trigger struct {
	Name    string
	Type    int32  // pg_trigger.tgtype bit mask
	Enabled string // pg_trigger.tgenabled: O, D, R or A
}

type partition struct{ Schema, Name, Bound string }

type sequenceInfo struct {
	DataType                             string
	Start, Increment, Min, Max           int64
	Cycle                                bool
	LastValue                            *int64
	OwnerSchema, OwnerTable, OwnerColumn zeronull.Text
	ColumnMin, ColumnMax                 *int64 // range of the owning column, nil unless smallint or integer
}

type extensionInfo struct {
	Version, Schema string
	Relocatable     bool
	Comment         zeronull.Text
}

// objectDetails is the computed result of get_object_details. Type selects which parts are filled.
type objectDetails struct {
	Type, Schema, Name string
	Relation           relation
	Columns            []column
	Constraints        []constraint
	Indexes            []index
	ReferencedBy       []reference
	Triggers           []trigger
	Partitions         []partition
	Sequence           sequenceInfo
	Extension          extensionInfo
}

// relkinds names each pg_class.relkind in an "is a <kind>, not a <object_type>" error, with the object_type that takes it.
var relkinds = map[string]struct{ name, objectType string }{
	"r": {"a table", "table"},
	"p": {"a partitioned table", "table"},
	"v": {"a view", "view"},
	"m": {"a materialized view", "view"},
	"S": {"a sequence", "sequence"},
	"i": {"an index", ""},
	"I": {"an index", ""},
	"f": {"a foreign table", "table"},
	"c": {"a composite type", ""},
	"t": {"a TOAST table", ""},
}

// readDetails resolves the object by exact name and reads everything its details need. objectType is already validated.
func readDetails(ctx context.Context, run readOnlyRunner, schemaName, name, objectType string) (objectDetails, error) {
	d := objectDetails{Type: objectType, Schema: schemaName, Name: name}
	err := readOnly(ctx, run, "object details", func(ctx context.Context, tx pgx.Tx) (err error) {
		if objectType == "extension" {
			d.Extension, err = one[extensionInfo](ctx, tx, inputErrorf("extension %q not installed", name), detailsExtensionSQL, name)
			return err
		}
		if err := requireSchema(ctx, tx, schemaName); err != nil {
			return err
		}
		notFound := inputErrorf("%s \"%s.%s\" not found", objectType, schemaName, name)
		if d.Relation, err = one[relation](ctx, tx, notFound, detailsRelationSQL, schemaName, name); err != nil {
			return err
		}
		if kind := relkinds[d.Relation.Kind]; kind.objectType != objectType {
			hint := ""
			if kind.objectType != "" {
				hint = "; pass object_type=" + kind.objectType
			}
			return inputErrorf("\"%s.%s\" is %s, not a %s%s", schemaName, name, cmp.Or(kind.name, "a relation of kind "+d.Relation.Kind), objectType, hint)
		}
		oid := d.Relation.OID
		if objectType == "sequence" {
			d.Sequence, err = one[sequenceInfo](ctx, tx, notFound, detailsSequenceSQL, schemaName, name, oid)
			return err
		}
		readPart(ctx, tx, &err, &d.Columns, detailsColumnsSQL, oid)
		if objectType == "table" {
			readPart(ctx, tx, &err, &d.Constraints, detailsConstraintsSQL, oid)
			readPart(ctx, tx, &err, &d.Indexes, detailsIndexesSQL, oid)
			readPart(ctx, tx, &err, &d.ReferencedBy, detailsReferencedBySQL, oid)
			readPart(ctx, tx, &err, &d.Triggers, detailsTriggersSQL, oid)
			readPart(ctx, tx, &err, &d.Partitions, detailsPartitionsSQL, oid)
		}
		return err
	})
	return d, err
}

// readPart fills part with the rows of sql for the relation oid. It does nothing once err is set.
func readPart[T any](ctx context.Context, tx pgx.Tx, err *error, part *[]T, sql string, oid uint32) {
	if *err == nil {
		*part, *err = db.Select[T](ctx, tx, sql, oid)
	}
}
