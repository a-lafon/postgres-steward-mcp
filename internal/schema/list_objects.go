package schema

import (
	"context"
	_ "embed"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/server"
)

var (
	//go:embed list_schemas.sql
	listSchemasSQL string
	//go:embed list_objects_tables.sql
	listTablesSQL string
	//go:embed list_objects_views.sql
	listViewsSQL string
	//go:embed list_objects_sequences.sql
	listSequencesSQL string
	//go:embed list_objects_extensions.sql
	listExtensionsSQL string
)

// access ends the rows of a listing whose objects the role of the connection may not all read.
type access struct {
	Readable bool
	Role     string // current_user, named in the unreadable note
}

type schemaRow struct {
	Name, Owner, Type string
	Tables            *int64 // nil for system schemas
	access
}

type tableRow struct {
	Name, Kind string
	Rows       *int64 // nil when never analyzed
	Size       int64
	access
}

type viewRow struct {
	Name, Kind string
	access
}

type sequenceRow struct {
	Name, DataType                string
	LastValue                     *int64 // nil before the first nextval, or when the role may not read it
	MinValue, MaxValue, Increment int64
}

type extensionRow struct {
	Name, Version, Schema string
	Relocatable           bool
}

// list writes the rows of sql as a table. noun names one of them. The arguments of sql are schemaName, unless it is "",
// and a row limit.
func list[T row](ctx context.Context, reg *server.Registry, noun, schemaName, sql string, columns ...string) (string, error) {
	cfg := reg.Config()
	var rows []T
	start := time.Now()
	err := readOnly(ctx, reg.DB(), "list "+noun+"s", func(ctx context.Context, tx pgx.Tx) (err error) {
		args := []any{cfg.MaxRows + 1} // the extra row says that more exist
		if schemaName != "" {
			if err := requireSchema(ctx, tx, schemaName); err != nil {
				return err
			}
			args = []any{schemaName, cfg.MaxRows + 1}
		}
		rows, err = db.Select[T](ctx, tx, sql, args...)
		return err
	})
	if err != nil {
		return "", err
	}
	return renderList(rows, noun, columns, cfg, time.Since(start))
}
