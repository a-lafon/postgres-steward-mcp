// Package schema holds the schema inspection tools: list_schemas, list_objects and get_object_details.
package schema

import (
	"context"
	_ "embed"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/format"
	"github.com/a-lafon/postgres-steward-mcp/internal/server"
)

// objectTypeSchema is the input schema property shared by list_objects and get_object_details.
const objectTypeSchema = `{"type":"string","description":"Object type","default":"table","enum":["table","view","sequence","extension"]}`

// Register adds the tools of group schema to r.
func Register(r *server.Registry) {
	var run readOnlyRunner = r.DB()
	cfg := r.Config()
	r.Add(server.Tool{
		Group:       "schema",
		Name:        "list_schemas",
		Title:       "List schemas",
		Description: "Lists the schemas of the database with their owner, type (user or system) and number of tables, user schemas first. Then call list_objects on a schema.",
		Schema:      `{"type":"object","properties":{}}`,
		Handler: server.Handle(func(ctx context.Context, _ struct{}) (string, error) {
			return list[schemaRow](ctx, run, cfg, "schema", "", listSchemasSQL, "schema_name", "owner", "type", "tables")
		}),
	})
	r.Add(server.Tool{
		Group:       "schema",
		Name:        "list_objects",
		Title:       "List objects",
		Description: "Lists the tables of a schema with their kind, estimated rows and size. Pass object_type for its views or sequences, or for the extensions of the database. Then call get_object_details on one object.",
		Schema: `{"type":"object","properties":{"schema_name":{"type":"string","description":"Schema name"},"object_type":` +
			objectTypeSchema + `},"required":["schema_name"]}`,
		Handler: server.Handle(func(ctx context.Context, in struct {
			SchemaName string `json:"schema_name"`
			ObjectType string `json:"object_type"`
		}) (string, error) {
			t, err := objectType(in.ObjectType)
			switch {
			case err != nil:
				return "", err
			case t == "extension":
				return list[extensionRow](ctx, run, cfg, t, "", listExtensionsSQL, "name", "version", "schema", "relocatable")
			case in.SchemaName == "":
				return "", inputErrorf("schema_name is required")
			case t == "view":
				return list[viewRow](ctx, run, cfg, t, in.SchemaName, listViewsSQL, "name", "kind")
			case t == "sequence":
				return list[sequenceRow](ctx, run, cfg, t, in.SchemaName, listSequencesSQL, "name", "data_type", "last_value", "max_value", "used")
			}
			return list[tableRow](ctx, run, cfg, t, in.SchemaName, listTablesSQL, "name", "kind", "rows", "size")
		}),
	})
	r.Add(server.Tool{
		Group:       "schema",
		Name:        "get_object_details",
		Title:       "Object details",
		Description: "Describes one table, view, sequence or extension. A table: estimated rows and size, its columns (type, key, NOT NULL, default, foreign key, comment), indexes, checks, partitions, the foreign keys that reference it, and triggers. A view: its columns and definition. A sequence or an extension: its settings.",
		Schema: `{"type":"object","properties":{"schema_name":{"type":"string","description":"Schema name"},` +
			`"object_name":{"type":"string","description":"Object name"},"object_type":` + objectTypeSchema +
			`},"required":["schema_name","object_name"]}`,
		Handler: server.Handle(func(ctx context.Context, in struct {
			SchemaName string `json:"schema_name"`
			ObjectName string `json:"object_name"`
			ObjectType string `json:"object_type"`
		}) (string, error) {
			t, err := objectType(in.ObjectType)
			if err != nil {
				return "", err
			}
			if in.ObjectName == "" || in.SchemaName == "" && t != "extension" {
				return "", inputErrorf("schema_name and object_name are required")
			}
			d, err := readDetails(ctx, run, in.SchemaName, in.ObjectName, t)
			if err != nil {
				return "", err
			}
			return renderDetails(d, cfg), nil
		}),
	})
}

// objectType returns the object_type that arg asks for, table by default.
func objectType(arg string) (string, error) {
	switch arg {
	case "":
		return "table", nil
	case "table", "view", "sequence", "extension":
		return arg, nil
	}
	return "", inputErrorf("unsupported object_type %q (valid: table, view, sequence, extension)", arg)
}

// inputError is a problem with the arguments or a missing object. Its text reaches the client unchanged.
type inputError struct{ msg string }

func (e *inputError) Error() string { return e.msg }

func inputErrorf(f string, a ...any) error { return &inputError{fmt.Sprintf(f, a...)} }

// readOnlyRunner is the only database capability the schema tools need: they never write, whatever the access mode.
type readOnlyRunner interface {
	ReadOnly(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error
}

// readOnly runs fn in a read-only transaction. Its error starts with what, unless it is an inputError.
func readOnly(ctx context.Context, run readOnlyRunner, what string, fn func(ctx context.Context, tx pgx.Tx) error) error {
	err := run.ReadOnly(ctx, fn)
	if _, ok := errors.AsType[*inputError](err); ok || err == nil {
		return err
	}
	return fmt.Errorf("%s: %w", what, err)
}

// one reads the only row of sql, or fails with notFound when there is none.
func one[T any](ctx context.Context, tx pgx.Tx, notFound error, sql string, args ...any) (row T, err error) {
	rows, err := db.Select[T](ctx, tx, sql, args...)
	if err != nil {
		return row, err
	}
	if len(rows) == 0 {
		return row, notFound
	}
	return rows[0], nil
}

//go:embed schema_exists.sql
var schemaExistsSQL string

// requireSchema fails with an inputError when the schema does not exist.
func requireSchema(ctx context.Context, tx pgx.Tx, name string) error {
	_, err := one[struct{ Found int }](ctx, tx, inputErrorf("schema %q not found", name), schemaExistsSQL, name)
	return err
}

// sequenceUsed returns the share of the sequence range already consumed, e.g. "0.0%". An ascending sequence
// counts from min toward max, a descending one (negative increment) from max toward min.
func sequenceUsed(last, minValue, maxValue, increment int64) string {
	if maxValue <= minValue { // no value left, such as a sequence that starts past what its column holds
		return format.Percent(1)
	}
	// float64 differences: int64 ones overflow on a range wider than 2^63.
	consumed := float64(last) - float64(minValue)
	if increment < 0 {
		consumed = float64(maxValue) - float64(last)
	}
	return format.Percent(consumed / (float64(maxValue) - float64(minValue)))
}
