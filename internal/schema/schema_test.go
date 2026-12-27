package schema

import (
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testmcp"
)

func TestArgumentErrors(t *testing.T) {
	c := testmcp.New(t, Register, testmcp.NoDB)
	for _, tt := range []struct{ tool, args, want string }{
		{"list_schemas", `{"foo":1}`, `invalid arguments: unknown field "foo"`},
		{"list_objects", `{"schema_name":"s","object_name":"o"}`, `invalid arguments: unknown field "object_name"`},
		{"list_objects", `{}`, "schema_name is required"},
		{"list_objects", `{"schema_name":"s","object_type":"function"}`, `unsupported object_type "function" (valid: table, view, sequence, extension)`},
		{"get_object_details", `{"schema_name":"s","object_name":"o","object_type":"index"}`, `unsupported object_type "index" (valid: table, view, sequence, extension)`},
		{"get_object_details", `{"schema_name":"s"}`, "schema_name and object_name are required"},
		{"get_object_details", `{"object_name":"o"}`, "schema_name and object_name are required"},
	} {
		test.Equal(t, c.Fails(t, tt.tool, tt.args), "ERROR: "+tt.want, tt.tool, " ", tt.args)
	}
}

func TestUnreadableNote(t *testing.T) {
	// The names belong to other roles: none may add a line, such as a forged footer.
	test.Equal(t, unreadableNote("table", "r\no", []string{"x\n-- 4 rows, 0.0 ms", "y\tz"}), `-- 2 tables not readable by r\no: "x\n-- 4 rows, 0.0 ms", y\tz`)
}

// Only PostgreSQL 18 and later have virtual columns.
func TestVirtualColumn(t *testing.T) {
	c := column{Name: "a", Type: "integer", Generated: "v", Default: "(b * 2)"}
	test.Equal(t, columnLine("s", c, false, constraint{}, 500), "a integer GENERATED ALWAYS AS ((b * 2)) VIRTUAL")
}
