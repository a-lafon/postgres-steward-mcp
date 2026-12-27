package main

import (
	"encoding/json"
	"fmt"
	"strings"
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

// checkSchema reports an array without items, wherever it is in the schema: some clients refuse the tool.
func checkSchema(t *testing.T, path string, v any) {
	t.Helper()
	switch v := v.(type) {
	case []any:
		for _, e := range v {
			checkSchema(t, path+"[]", e)
		}
	case map[string]any:
		if strings.Contains(fmt.Sprint(v["type"]), "array") && v["items"] == nil {
			t.Errorf("array without items: %s", path)
		}
		for k, e := range v {
			checkSchema(t, path+"."+k, e)
		}
	}
}

func TestToolsOfEachGroup(t *testing.T) {
	for group, want := range map[string][]string{
		"schema":  {"get_object_details: Object details", "list_objects: List objects", "list_schemas: List schemas"},
		"query":   {"execute_sql: Execute SQL"},
		"explain": {"explain_query: Explain query"},
		"stats":   {"get_top_queries: Top queries"},
		"health":  {"analyze_db_health: Database health"},
		"index":   {"analyze_query_indexes: Index advice for queries", "analyze_workload_indexes: Index advice for workload"},
		"locks":   {"analyze_locks: Lock waits"},
	} {
		var got []string
		for _, tool := range testmcp.New(t, registerTools, "--tools="+group, testmcp.NoDB).Tools(t) {
			got = append(got, tool.Name+": "+tool.Annotations.Title)
		}
		test.Equal(t, got, want, group)
	}
}
