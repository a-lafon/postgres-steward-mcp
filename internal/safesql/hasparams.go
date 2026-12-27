package safesql

import (
	"slices"
	"strings"
)

// HasParams reports whether sql holds a `$n` parameter reference. It reads the lexer tokens, so a `$n` inside a
// string, a quoted identifier, a dollar quote or a comment does not count. A text the lexer cannot scan reports
// false: Postgres refuses it anyway.
func HasParams(sql string) bool {
	if !strings.Contains(sql, "$") {
		return false
	}
	toks, _ := scan(sql)
	return slices.ContainsFunc(toks, func(t scanToken) bool { return t.Kind == "PARAM" })
}
