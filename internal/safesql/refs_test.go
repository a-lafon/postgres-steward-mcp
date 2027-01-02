package safesql

import (
	"fmt"
	"strings"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

// relations renders rels as "schema.name/alias,name": an opaque one has no name.
func relations(rels []RelRef) string {
	var out []string
	for _, r := range rels {
		s := strings.TrimPrefix(r.Schema+"."+r.Name, ".")
		if r.Alias != "" {
			s += "/" + r.Alias
		}
		out = append(out, s)
	}
	return strings.Join(out, ",")
}

// Each reference is shown as sql writes it from Pos to the end of Column.
func TestRefs(t *testing.T) {
	uses := map[Use]string{UseEq: "eq", UseRange: "range", UseSort: "sort", UseOther: "other"}
	for sql, want := range map[string]string{
		"SELECT * FROM events e, orders WHERE e.account_id = 1 AND status = 'x'": "e.account_id:eq[events/e] status:eq[events/e,orders]",
		"SELECT * FROM public.events WHERE public.events.kind = $1":              "public.events.kind:eq[public.events]",
		"SELECT * FROM events e WHERE events.kind = 'a' AND zz.a = $12":          "events.kind:eq[] zz.a:eq[]", // the alias hides the name
		"SELECT * FROM a JOIN b ON a.id = b.a_id JOIN c ON c.b_id = b.id WHERE c.kind = 'x'": "a.id:eq[a] b.a_id:eq[b] c.b_id:eq[c] b.id:eq[b] " +
			"c.kind:eq[c]",
		"SELECT * FROM t WHERE a < 1 AND b BETWEEN 1 AND 2 AND c LIKE 'x%' AND d IN (1, 2) AND e IS NULL AND i = ANY(ARRAY[1])": "a:range[t] b:range[t] " +
			"c:range[t] d:eq[t] e:eq[t] i:eq[t]",
		"SELECT * FROM t WHERE f IS NOT NULL AND g <> 1 AND lower(h) = 'x'":                         "f:other[t] g:other[t] h:other[t]",
		"SELECT kind FROM t WHERE id = 1 GROUP BY kind HAVING count(y) > 1 ORDER BY z DESC":         "id:eq[t] y:other[t] z:sort[t]",
		"SELECT * FROM a WHERE x IN (SELECT y FROM b WHERE z = 1)":                                  "x:eq[a] z:eq[b]",
		"SELECT * FROM a WHERE EXISTS (SELECT 1 FROM b WHERE b.k = a.k)":                            "b.k:eq[b] a.k:eq[a]",
		"SELECT (SELECT max(v) FROM b WHERE b.k = 1) FROM a WHERE x = 1":                            "b.k:eq[b] x:eq[a]", // in source order
		"WITH c AS (SELECT * FROM t WHERE p = 1) SELECT * FROM c JOIN u ON c.id = u.id WHERE n = 1": "p:eq[t] c.id:eq[/c] u.id:eq[u] n:eq[/c,u]",
		"SELECT * FROM a JOIN (SELECT id FROM b) s ON s.id = a.id":                                  "s.id:eq[/s] a.id:eq[a]",
		"SELECT * FROM a WHERE x = 1 UNION SELECT * FROM b WHERE y = 1":                             "x:eq[a] y:eq[b]",
		// USING compares a column of each side, and the parser gives the position of the table before it.
		"SELECT * FROM a JOIN b USING (x, y) WHERE z = 1":                     "b USING (x:eq[a] b USING (x:eq[b] b USING (x, y:eq[a] b USING (x, y:eq[b] z:eq[a,b]",
		"SELECT * FROM a CROSS JOIN b LEFT JOIN c d USING (x)":                "c d USING (x:eq[a] c d USING (x:eq[b] c d USING (x:eq[c/d]",
		"SELECT * FROM t WHERE db.s.t.c = 1 GROUP BY a HAVING count(t.*) > 1": "",
		"": "", "DELETE FROM t WHERE a = 1": "",
	} {
		refs, err := Refs(sql)
		test.NoErr(t, err)
		var got []string
		for _, r := range refs {
			qualifier, _, _ := strings.Cut(sql[r.Pos:], r.Column)
			got = append(got, fmt.Sprintf("%s%s:%s[%s]", qualifier, r.Column, uses[r.Use], relations(r.Rels)))
		}
		test.Equal(t, strings.Join(got, " "), want, sql)
	}
	_, err := Refs("SELEC 1")
	test.Err(t, err, "syntax error")
	_, err = Refs("SELECT * FROM a WHERE EXISTS (SELECT 1 FROM b NATURAL JOIN c)")
	test.Err(t, err, "the columns of a NATURAL JOIN are not known: name them with USING or ON")
}

func TestRelations(t *testing.T) {
	for sql, want := range map[string]string{
		"SELECT 1": "", "SELECT * FROM pg_catalog.pg_class c JOIN b ON true": "pg_catalog.pg_class/c,b",
		"WITH c AS (SELECT * FROM t) SELECT * FROM c": "t,/c",
		// A CTE with the name of the table that it reads.
		"WITH t AS (SELECT * FROM t) SELECT * FROM t":                                      "t,/t",
		"WITH t AS (SELECT 1), u AS (SELECT * FROM t) SELECT * FROM u":                     "/t,/u",
		"WITH RECURSIVE t AS (SELECT 1 UNION ALL SELECT * FROM t) TABLE t":                 "/t,/t",
		"SELECT * FROM (WITH t AS (SELECT 1) TABLE t) s, t WHERE EXISTS (TABLE public.t)":  "/s,t,/t,public.t",
		"WITH t AS (SELECT 1) SELECT * FROM (WITH u AS (TABLE t) TABLE u) s UNION TABLE t": "/s,/t,/u,/t",
	} {
		rels, err := Relations(sql)
		test.NoErr(t, err)
		test.Equal(t, relations(rels), want, sql)
	}
	_, err := Relations("SELEC 1")
	test.Err(t, err, "syntax error")
}
