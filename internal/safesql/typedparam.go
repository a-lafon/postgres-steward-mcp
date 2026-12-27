package safesql

import (
	"reflect"
	"slices"
	"strings"
)

// RewriteTypedParams rewrites the typed-literal form that pg_stat_statements produces, `<type> $n`, to the
// valid `$n::<type>` that the literal meant (`interval $1` becomes `$1::interval`, `interval $1 day to second`
// becomes `$1::interval day to second`). `<type> $n` is not SQL, so neither the parser nor Postgres accepts it.
//
// Only lexer tokens are rewritten: a `$1` in a string, a quoted identifier, a dollar quote or a comment is
// untouched. The text is returned as given when it has nothing to rewrite, cannot be scanned, or would not keep
// its parse tree (locations aside). The rewrite only
// adds a cast around a parameter: it adds no function call and no statement, so the policy check must run on
// the returned text, which is the text to execute.
func RewriteTypedParams(sql string) string {
	if !strings.Contains(sql, "$") {
		return sql
	}
	toks, err := scan(sql)
	if err != nil {
		return sql
	}
	// Comments never take part in a match.
	code := slices.DeleteFunc(toks, func(t scanToken) bool { return t.Kind == "C_COMMENT" || t.Kind == "SQL_COMMENT" })
	var b strings.Builder
	last := 0
	for i := 0; i < len(code); i++ {
		param := typedParam(sql, code, i)
		if param == 0 {
			continue
		}
		b.WriteString(sql[last:code[i].Start])
		b.WriteString(sql[code[param].Start:code[param].End])
		b.WriteString("::")
		b.WriteString(sql[code[i].Start:code[param-1].End])
		last, i = code[param].End, param
	}
	if last == 0 {
		return sql
	}
	out := b.String() + sql[last:]
	// The parser reads `<type> $n` as a cast of the parameter, so a true match keeps the parse tree. A keyword
	// that legitimately precedes a parameter (`json_object('a' VALUE $1)`, `xmlparse(CONTENT $1)`) changes it, and
	// so does a type that a cast cuts to one character (`char $1`): keep the text as given then.
	before, err := parse(sql)
	if err != nil {
		return sql
	}
	after, err := parse(out)
	if err != nil || !reflect.DeepEqual(stripLocations(before), stripLocations(after)) {
		return sql
	}
	return out
}

// stripLocations removes the "location" keys of a parse tree, which are the only thing a rewrite moves.
func stripLocations(tree map[string]any) map[string]any {
	walk(tree, func(_ string, body map[string]any) { delete(body, "location") })
	return tree
}

// noType are the non-reserved keywords that can stand right before a parameter in valid SQL (`ORDER BY $1`,
// `FETCH FIRST $1 ROWS`, `BETWEEN $1 AND $2`, `AT TIME ZONE $1`, `LIKE … ESCAPE $1`, `ROWS $1 PRECEDING`).
// Reserved keywords (LIMIT, WHERE, AND, CASE, …) are excluded by their class.
var noType = map[string]bool{
	"by": true, "first": true, "next": true, "zone": true, "escape": true, "between": true, "rows": true,
	"range": true, "groups": true, "of": true, "only": true,
}

// typedParam reads `<type> $n` starting at code[i]. It returns the index of the parameter, or 0. The type is
// code[i:param]; the fields that can follow the parameter of an interval (`interval $1 day to second`) also follow the
// type in a cast, so they stay where they are.
func typedParam(sql string, code []scanToken, i int) int {
	text := func(j int) string {
		if j < 0 || j >= len(code) {
			return ""
		}
		return strings.ToLower(sql[code[j].Start:code[j].End])
	}
	isName := func(j int) bool {
		t := code[j]
		return t.Kind == "IDENT" || (t.Keyword == "UNRESERVED_KEYWORD" || t.Keyword == "COL_NAME_KEYWORD") && !noType[text(j)]
	}
	if !isName(i) || text(i-1) == "." {
		return 0
	}
	j := i + 1
	for text(j) == "." && j+1 < len(code) && isName(j+1) { // schema.type
		j += 2
	}
	// next moves j after words when they come next.
	next := func(words ...string) bool {
		for k, w := range words {
			if text(j+k) != w {
				return false
			}
		}
		j += len(words)
		return true
	}
	first := ""
	if j == i+1 { // a bare name: the only case with multi-word forms
		first = text(i)
	}
	switch first { // double precision, character varying, national char, bit varying
	case "double":
		next("precision")
	case "character", "char", "nchar", "bit":
		next("varying")
	case "national":
		if next("character") || next("char") {
			next("varying")
		}
	}
	if text(j) == "(" { // type modifier: numeric(5,2), interval(3), char(2)
		k := j + 1
		for k < len(code) && (code[k].Kind == "ICONST" || text(k) == ",") {
			k++
		}
		if k == j+1 || text(k) != ")" {
			return 0
		}
		j = k + 1
	}
	if (first == "timestamp" || first == "time") && !next("with", "time", "zone") {
		next("without", "time", "zone")
	}
	if j >= len(code) || code[j].Kind != "PARAM" {
		return 0
	}
	return j
}
