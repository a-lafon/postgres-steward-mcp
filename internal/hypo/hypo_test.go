package hypo

import (
	"strings"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

func TestDDL(t *testing.T) {
	on := func(table string, columns ...string) Index { return Index{Table: table, Columns: columns} }
	const invalid = "invalid hypothetical index: "
	for _, tt := range []struct {
		idx  Index
		want string // the CREATE INDEX text or the error
	}{
		{on("public.events", "account_id", "Created_At"), `CREATE INDEX ON "public"."events" USING btree ("account_id", "created_at")`},
		{Index{Table: "Events", Columns: []string{"a"}, Using: "HASH"}, `CREATE INDEX ON "events" USING hash ("a")`},
		{on(`"My Table"`, `"Col ""x"""`), `CREATE INDEX ON "My Table" USING btree ("Col ""x""")`},
		{on(`s."a.b"`, strings.Fields(strings.Repeat("c ", 32))...), `CREATE INDEX ON "s"."a.b" USING btree ("c"` + strings.Repeat(`, "c"`, 31) + ")"},
		{on("events) ; DROP TABLE x; --", "a"), invalid + `table "events) ; DROP TABLE x; --" is not a valid [schema.]name`},
		{on("", "a"), invalid + `table "" is not a valid [schema.]name`},
		{on("1s.events", "a"), invalid + `table "1s.events" is not a valid [schema.]name`},
		{on("a.b.c", "a"), invalid + `table "a.b.c" is not a valid [schema.]name`},
		{on(`""`, "a"), invalid + `table "\"\"" is not a valid [schema.]name`},
		{on(`"abc`, "a"), invalid + `table "\"abc" is not a valid [schema.]name`},
		{on("events"), invalid + "columns must not be empty"},
		{on("events", make([]string, 33)...), invalid + "too many columns (max 32)"},
		{on("events", "lower(email)"), invalid + `column "lower(email)" is not a valid identifier`},
		{on("events", "a.b"), invalid + `column "a.b" is not a valid identifier`},
		{Index{Table: "events", Columns: []string{"a"}, Using: "btree; x"}, invalid + `using "btree; x" is not a valid access method name`},
	} {
		got, err := ddl(tt.idx)
		if err != nil {
			got = err.Error()
		}
		test.Equal(t, got, tt.want)
		test.Equal(t, Validate([]Index{tt.idx}), err)
	}
}

func TestRequire(t *testing.T) {
	test.NoErr(t, Require(db.Info{Extensions: map[string]string{"hypopg": "1.4"}}, "indexes need"))
	test.Err(t, Require(db.Info{VersionNum: 160004}, "indexes need"),
		"indexes need the hypopg extension: run CREATE EXTENSION hypopg (the server needs the postgresql-16-hypopg package)")
}

func TestParsePlan(t *testing.T) {
	const scan = `{"Node Type": "Seq Scan", "Parallel Aware": true, "Scan Direction": "Backward", "Schema": "public", "Relation Name": "events",
		"Index Name": "i", "Index Cond": "c", "Filter": "f", "Rows Removed by Filter": 99, "Actual Rows": 4, "Actual Loops": 3, "Actual Total Time": 1.5}`
	const join = `{"Node Type": "Hash Join", "Join Type": "Inner", "Hash Cond": "h", "Merge Cond": "m", "Join Filter": "j", "Workers Planned": 2,
		"Total Cost": 4000.5, "Plan Rows": 40, "Sort Space Type": "Disk", "Sort Space Used": 2048, "Plans": [` + scan + `]}`
	got, err := parsePlan(`[{"Plan": `+join+`, "Planning Time": 0.1, "Execution Time": 2.5}]`, []string{"x"})
	test.NoErr(t, err)
	test.Equal(t, got, &Plan{ExecutionMs: 2.5, Indexes: []string{"x"}, Root: &Node{
		NodeType: "Hash Join", JoinType: "Inner", HashCond: "h", MergeCond: "m", JoinFilter: "j", WorkersPlanned: 2,
		TotalCost: 4000.5, PlanRows: 40, SortSpaceType: "Disk", SortSpaceUsedKB: 2048, Plans: []*Node{
			{NodeType: "Seq Scan", ParallelAware: true, ScanDirection: "Backward", Schema: "public", Relation: "events", Index: "i", IndexCond: "c", Filter: "f",
				RowsRemovedByFilter: new(99.0), ActualRows: 4, Loops: 3, ActualTotalMs: 1.5}}}})
	for _, bad := range []string{"", "{}", "[]", "[{}]", `[{"Plan":{}},{"Plan":{}}]`, "nope"} {
		_, err := parsePlan(bad, nil)
		test.Err(t, err, "unexpected EXPLAIN output")
	}
}
