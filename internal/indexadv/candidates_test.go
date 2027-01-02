package indexadv

import (
	"strings"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/safesql"
	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

func testTable(oid int64, kind, schema, name string, cols ...string) *table {
	t := &table{OID: oid, Kind: kind, Schema: schema, Name: name, Quoted: schema + "." + name, cols: map[string]*column{}}
	for _, c := range cols {
		t.cols[c] = &column{Name: c, Quoted: c, Long: c == "long"}
	}
	return t
}

// The candidates of the queries on a few tables, in evaluation order. A * marks those whose columns one query uses
// together.
func TestCandidates(t *testing.T) {
	existing := map[int64][][]string{2: {{"id"}, {"a_id", "id"}}}
	for sqls, want := range map[string]string{
		"SELECT * FROM t WHERE a = 1 ORDER BY b": "t(a)* t(b)* t(a,b)*",
		// The order of the columns: the best use, then the first position in the workload.
		"SELECT * FROM t WHERE c > 1 AND b = 1 ORDER BY a":                   "t(a)* t(b)* t(c)* t(b,a)* t(b,c)* t(c,a)* t(b,c,a)*",
		"SELECT * FROM t WHERE c = 1 AND b = 1; SELECT * FROM t WHERE a = 1": "t(a)* t(b)* t(c)* t(b,a) t(c,a) t(c,b)* t(c,b,a)",
		"SELECT * FROM t WHERE a > 1 AND b = 1; SELECT * FROM t WHERE a = 1": "t(a)* t(b)* t(a,b)*",
		"SELECT * FROM t WHERE a = 1 AND b = 1 AND c = 1 AND d = 1": "t(a)* t(b)* t(c)* t(d)* t(a,b)* t(a,c)* t(a,d)* " +
			"t(b,c)* t(b,d)* t(c,d)* t(a,b,c)* t(a,b,d)* t(a,c,d)* t(b,c,d)*",
		"SELECT * FROM t, audit.z WHERE t.a = 1 AND z.x = 1":                       "audit.z(x)* t(a)*",
		"SELECT * FROM b WHERE id = 1 AND a_id = 1":                                "b(a_id)* b(id,a_id)*", // the others exist
		"SELECT * FROM c WHERE long = 'x' AND kind = 'k'":                          "c(kind)*",
		"SELECT * FROM a JOIN t ON a.id = t.a JOIN c ON c.b_id = t.b":              "a(id)* c(b_id)* t(a)* t(b)* t(a,b)*",
		"SELECT * FROM a JOIN b USING (id) JOIN c USING (b_id)":                    "a(id)* c(b_id)*", // b(id) exists
		"WITH t AS (SELECT * FROM t WHERE a = 1) SELECT * FROM t WHERE b = 1":      "t(a)*",
		"SELECT x FROM a WHERE id = 1":                                             "a(id)*", // not the select list
		"SELECT * FROM a, b WHERE b.a_id = 1":                                      "b(a_id)*",
		"SELECT * FROM a, b WHERE x = 1":                                           "a(x)*",
		"SELECT * FROM a, b WHERE id = 1":                                          "", // two tables have it
		"SELECT * FROM a WHERE nope = 1":                                           "",
		"SELECT * FROM a WHERE nope.x = 1":                                         "",
		"SELECT * FROM a, a WHERE x = 1":                                           "a(x)*", // a self join counts once
		"SELECT * FROM v WHERE x = 1":                                              "",      // no index on a view
		"SELECT * FROM a, v WHERE x = 1":                                           "",
		"SELECT * FROM pg_class WHERE relname = 'x'":                               "",
		"SELECT * FROM (SELECT 1 AS x) s WHERE x = 1":                              "",
		"SELECT * FROM a, b, (SELECT 1 AS y) s WHERE id = 1":                       "",
		"SELECT * FROM a JOIN (SELECT id AS bid FROM b) s ON bid = a.id WHERE x=1": "a(id)* a(x)* a(id,x)*",
	} {
		for range 5 { // the iteration order of a map must not show
			tables := map[relKey]*table{
				{"", "a"}:        testTable(1, "r", "public", "a", "id", "x"),
				{"", "b"}:        testTable(2, "r", "public", "b", "id", "a_id"),
				{"", "c"}:        testTable(3, "r", "public", "c", "b_id", "kind", "long"),
				{"", "t"}:        testTable(4, "r", "public", "t", "a", "b", "c", "d", "e"),
				{"audit", "z"}:   testTable(5, "r", "audit", "z", "x"),
				{"", "v"}:        testTable(6, "v", "public", "v", "x"),
				{"", "pg_class"}: testTable(7, "r", "pg_catalog", "pg_class", "relname"),
			}
			var qs []*query
			for i, sql := range strings.Split(sqls, ";") {
				refs, err := safesql.Refs(sql)
				test.NoErr(t, err)
				qs = append(qs, &query{refs: refs, n: i + 1})
			}
			var got []string
			for _, c := range candidates(collectUse(qs, tables), existing) {
				key := strings.TrimPrefix(c.key, "public.")
				if c.together {
					key += "*"
				}
				got = append(got, key)
			}
			test.Equal(t, strings.Join(got, " "), want, sqls)
		}
	}
}
