package main

import (
	"encoding/json"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testmcp"
)

// toolListBudget caps the tool definitions a client loads into the model's context at the start of every session:
// the tools of tools/list, as JSON. Raise it on purpose, in the pull request that needs the room.
const toolListBudget = 8192

func TestToolListStaysCompact(t *testing.T) {
	b, err := json.Marshal(listedTools(t))
	test.NoErr(t, err)
	t.Logf("tools/list: %d bytes of JSON, budget %d", len(b), toolListBudget)
	if len(b) > toolListBudget {
		t.Errorf("tools/list is %d bytes of JSON, over the budget of %d bytes", len(b), toolListBudget)
	}
}

// What an MCP client relies on in the definition of every tool.
func TestToolDefinitions(t *testing.T) {
	for _, tool := range listedTools(t) {
		t.Run(tool.Name, func(t *testing.T) {
			a := tool.Annotations
			if a.Title == "" || tool.Description == "" || !a.ReadOnlyHint || *a.DestructiveHint || tool.OutputSchema != nil {
				t.Errorf("tool = %+v, annotations = %+v", tool, a)
			}
			checkSchema(t, "", tool.InputSchema)
		})
	}
}

// checkSchema reports an array without items, which makes some clients refuse the tool, and a property without a type.
func checkSchema(t *testing.T, path string, schema any) {
	t.Helper()
	s := schema.(map[string]any)
	if s["type"] == nil || s["type"] == "array" && s["items"] == nil {
		t.Errorf("property %q: %v", path, s)
	}
	if s["items"] != nil {
		checkSchema(t, path+"[]", s["items"])
	}
	props, _ := s["properties"].(map[string]any)
	for name, p := range props {
		checkSchema(t, path+"."+name, p)
	}
}

func TestToolsOfEachGroup(t *testing.T) {
	for group, want := range map[string][]string{
		"schema":  {"get_object_details", "list_objects", "list_schemas"},
		"query":   {"execute_sql"},
		"explain": {"explain_query"},
		"stats":   {"get_top_queries"},
		"health":  {"analyze_db_health"},
		"index":   {"analyze_query_indexes", "analyze_workload_indexes"},
		"locks":   {"analyze_locks"},
	} {
		var got []string
		for _, tool := range testmcp.New(t, registerTools, "--tools="+group, testmcp.NoDB).Tools(t) {
			got = append(got, tool.Name)
		}
		test.Equal(t, got, want, group)
	}
}
