package indexadv

import (
	"strings"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testmcp"
)

// The server has no database to reach: a call that passes every check of its arguments fails to connect.
func TestArguments(t *testing.T) {
	const accepted = "ERROR: cannot connect to the database: "
	c := testmcp.New(t, Register, testmcp.NoDB)
	for queries, want := range map[string]string{
		"":                               "ERROR: Please provide a non-empty list of queries to analyze.",
		`""`:                             accepted,
		`""` + strings.Repeat(`,""`, 9):  accepted,
		`""` + strings.Repeat(`,""`, 10): "ERROR: Please provide a list of up to 10 queries to analyze.",
	} {
		got := c.Fails(t, "analyze_query_indexes", `{"queries":[`+queries+`]}`)
		if !strings.HasPrefix(got, want) {
			t.Errorf("queries %s: got %q, want %q", queries, got, want)
		}
	}
	for args, want := range map[string]string{
		`"method":"dta"`:                    accepted,
		`"method":"llm"`:                    `ERROR: method "llm" is not supported by postgres-steward-mcp; use "dta"`,
		`"method":"x"`:                      `ERROR: invalid method "x": use dta`,
		`"max_index_size_mb":1`:             accepted,
		`"max_index_size_mb":0`:             "ERROR: max_index_size_mb must be at least 1",
		`"max_index_size_mb":-3`:            "ERROR: max_index_size_mb must be at least 1",
		`"max_index_size_mb":8796093022207`: accepted,
		`"max_index_size_mb":8796093022208`: "ERROR: max_index_size_mb must be at most 8796093022207", // or its bytes would overflow
		`"max_index_size_mb":"1"`:           "ERROR: invalid arguments: ",
	} {
		for tool, in := range map[string]string{"analyze_query_indexes": `{"queries":["SELECT 1"],` + args + `}`, "analyze_workload_indexes": `{` + args + `}`} {
			got := c.Fails(t, tool, in)
			if !strings.HasPrefix(got, want) {
				t.Errorf("%s %s: got %q, want %q", tool, in, got, want)
			}
		}
	}
	budget, err := workloadArgs{}.maxBytes()
	test.NoErr(t, err)
	test.Equal(t, budget, 10000<<20)
	test.Contains(t, sizeProperty, `"default":10000,`)
	test.Equal(t, c.Fails(t, "analyze_workload_indexes", `{"queries":["SELECT 1"]}`), `ERROR: invalid arguments: unknown field "queries"`)
}
