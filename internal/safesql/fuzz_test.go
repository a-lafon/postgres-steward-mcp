package safesql

import (
	"fmt"
	"strings"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

// FuzzSafeSQL runs the whole database-free surface on arbitrary text. Most of what reaches it was written by
// nobody here: indexadv rewrites, checks and walks the statements pg_stat_statements hands back, which come
// from every other client of the server. Nothing may panic, the rewrite must settle in one pass, since a query
// read from get_top_queries can be passed back to explain and rewritten again, and a statement Check accepts
// must be the single allowed statement Classify reads.
func FuzzSafeSQL(f *testing.F) {
	p := policy(f, "", "")
	for _, c := range append(test.Corpus(f, "attacks.sql"), test.Corpus(f, "legit.sql")...) {
		f.Add(c.SQL)
	}
	for _, sql := range []string{
		"SELECT count(*) FROM events WHERE created_at < now() - interval $1", "SELECT interval $1 day to second, interval(3) $2",
		"SELECT json_object('a' VALUE $1)", "", "$", "$1", "'", "\\", "--", "/*", "SELECT $1::",
		"$''$''",   // erased naively, it reads $$1$$2: a dollar-quoted string
		"A\u00850", // one name for the lexer: splitting it at the Unicode space would leave the constant 0
	} {
		f.Add(sql)
	}
	f.Fuzz(func(t *testing.T, sql string) {
		// What EraseLiterals returns must hold no constant and no comment, whatever the text of the other session.
		if erased := EraseLiterals(sql); erased != Unreadable {
			toks, _ := scan(strings.TrimSuffix(erased, " …"))
			for _, tk := range toks {
				if literalKinds[tk.Kind] || tk.Kind == "C_COMMENT" || tk.Kind == "SQL_COMMENT" {
					t.Errorf("EraseLiterals(%q) = %q keeps a %s", sql, erased, tk.Kind)
				}
			}
		}
		out := RewriteTypedParams(sql)
		test.Equal(t, RewriteTypedParams(out), out, "second rewrite")
		for _, s := range []string{sql, out} {
			HasParams(s)
			_, _ = Refs(s)
			_, _ = Relations(s)
			if st, err := Check(s, p); err == nil {
				test.Equal(t, fmt.Sprint(Classify(s)), fmt.Sprint(1, st.Kind, nil), "Classify, accepted by Check")
			}
		}
	})
}
