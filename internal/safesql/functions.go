package safesql

import (
	"cmp"
	"slices"
	"strings"
)

// call is a function call of a statement, or a name written as a field. Its names keep the case the parser reported,
// which is the spelling pg_proc holds for a quoted identifier.
type call struct {
	FuncRef
	loc float64
}

// HasFuncCall reports whether sql calls at least one function, that is
// whether running only part of it could leave anything behind. A statement
// the parser cannot read takes the cautious side.
func HasFuncCall(sql string) bool {
	stmts, err := parseStatements(sql)
	return err != nil || len(funcCalls(stmts)) > 0
}

// funcCalls returns every FuncCall anywhere under n, and the SQL/JSON and
// MERGE syntax that older servers read as one (sqlJSON), in source order. The
// walk is generic on purpose: no clause can be forgotten.
func funcCalls(n any) []call {
	var calls []call
	walk(n, func(key string, body map[string]any) {
		if key == "JsonFuncExpr" {
			key = str(body["op"])
		}
		if name := sqlJSON[key]; name != "" {
			calls = append(calls, call{FuncRef{Name: name, Full: name}, firstLocation(body)})
		}
		if key != "FuncCall" {
			return
		}
		parts := names(body["funcname"])
		if len(parts) == 0 {
			return
		}
		c := call{FuncRef{Name: parts[len(parts)-1], Full: strings.Join(parts, ".")}, location(body)}
		if len(parts) > 1 {
			c.Schema = parts[len(parts)-2]
		}
		calls = append(calls, c)
	})
	slices.SortStableFunc(calls, func(a, b call) int { return cmp.Compare(a.loc, b.loc) })
	return calls
}

// sqlJSON names the function of each node that the parser, which follows PostgreSQL 17, reads as SQL/JSON or MERGE
// syntax: PostgreSQL 14 to 16 read some of these as the call of a function of that name, which a user may have
// created. A JsonFuncExpr is found by its operator.
var sqlJSON = map[string]string{
	"JSON_VALUE_OP": "json_value", "JSON_QUERY_OP": "json_query", "JSON_EXISTS_OP": "json_exists", "JsonParseExpr": "json",
	"JsonScalarExpr": "json_scalar", "JsonSerializeExpr": "json_serialize", "JsonArrayConstructor": "json_array",
	"JsonArrayQueryConstructor": "json_array", "JsonObjectConstructor": "json_object", "JsonArrayAgg": "json_arrayagg",
	"JsonObjectAgg": "json_objectagg", "MergeSupportFunc": "merge_action",
}

// implicitCalls returns the names PostgreSQL may read as the call of a function with one argument: every field of a
// field selection, (expr).f, and the last name of a qualified column reference, alias.f. When expr or alias has no
// field f, PostgreSQL calls f(expr), or f(alias) with the row of a table or the value of a function in FROM. Most
// such names are columns, which only the catalog tells apart. They come in source order, then by name.
func implicitCalls(n any) []call {
	var calls []call
	add := func(name string, loc float64) {
		calls = append(calls, call{FuncRef{Name: name, Full: name, Implicit: true}, loc})
	}
	walk(n, func(key string, body map[string]any) {
		switch key {
		case "A_Indirection": // every field: in (x).f.g, f(x) is a value whose field g may be g(f(x))
			loc := firstLocation(body["arg"]) // once: it reads the whole argument
			for _, f := range list(body["indirection"]) {
				if k, s := node(f); k == "String" {
					add(str(s["sval"]), loc)
				}
			}
		case "ColumnRef": // a.b, s.a.b: only the last name can be a function
			if parts := names(body["fields"]); len(parts) > 1 {
				add(parts[len(parts)-1], location(body))
			}
		}
	})
	slices.SortFunc(calls, func(a, b call) int { return cmp.Or(cmp.Compare(a.loc, b.loc), cmp.Compare(a.Name, b.Name)) })
	return calls
}

// location returns the byte offset of a node, which the tree leaves out when it is 0.
func location(body map[string]any) float64 {
	l, _ := body["location"].(float64)
	return l
}

// firstLocation returns the smallest location under n, or -1: an A_Indirection has none of its own.
func firstLocation(n any) float64 {
	first := -1.0
	walk(n, func(_ string, body map[string]any) {
		if l, ok := body["location"].(float64); ok && l >= 0 && (first < 0 || l < first) {
			first = l
		}
	})
	return first
}
