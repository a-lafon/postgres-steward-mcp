package safesql

import (
	"cmp"
	"errors"
	"maps"
	"slices"
)

// Use is how a column is used in a condition clause. A smaller value is a stronger use for an index.
type Use int

// The uses, from the strongest to the weakest for an index.
const (
	// UseEq is an equality: =, IN, = ANY, IS NULL or a join equality.
	UseEq Use = iota
	// UseRange is a range: <, <=, >, >=, BETWEEN or LIKE.
	UseRange
	// UseSort is an ORDER BY key.
	UseSort
	// UseOther is any other use: a function argument, <>, IS NOT NULL, a bare boolean.
	UseOther
)

// RelRef is a relation of a FROM clause. A RelRef with an empty Name is opaque: a subquery, a CTE, a function
// or any other FROM item whose columns the catalog cannot tell.
type RelRef struct{ Schema, Name, Alias string }

// ColumnRef is a column reference found in a condition clause.
type ColumnRef struct {
	Column string
	Use    Use
	// Pos is the byte offset of the reference in the SQL text.
	Pos int
	// Rels is the one relation the reference is qualified with, or every relation of its scope when it is
	// unqualified. It is empty when the qualifier matches no relation of the scope.
	Rels []RelRef
}

// Refs returns the column references of the condition clauses of sql, in source order: WHERE, every JOIN
// condition at any nesting depth, HAVING and ORDER BY of each SELECT scope, subqueries and CTEs included.
// The select list and GROUP BY are not collected. A multi-statement text is read as its first statement. A NATURAL JOIN
// is an error: the text does not name the columns that it compares.
func Refs(sql string) ([]ColumnRef, error) {
	c, err := collect(sql)
	if c.natural {
		err = errors.New("the columns of a NATURAL JOIN are not known: name them with USING or ON")
	}
	slices.SortStableFunc(c.refs, func(a, b ColumnRef) int { return cmp.Compare(a.Pos, b.Pos) })
	return c.refs, err
}

// Relations returns every relation of the FROM clauses of sql, at any depth, in source order. A CTE
// reference, a subquery or a function appears as an opaque RelRef (empty Name).
func Relations(sql string) ([]RelRef, error) {
	c, err := collect(sql)
	return c.rels, err
}

// refScope is the FROM list of one SELECT, with the scope that encloses it.
type refScope struct {
	rels   []RelRef
	parent *refScope
}

type refCollector struct {
	ctes    map[string]bool // those that the current scope sees
	refs    []ColumnRef
	rels    []RelRef
	natural bool // sql has a NATURAL JOIN
}

// collect walks the first statement of sql. On an error, it has collected nothing.
func collect(sql string) (*refCollector, error) {
	stmts, err := parseStatements(sql)
	c := &refCollector{ctes: map[string]bool{}}
	if len(stmts) > 0 {
		if name, body := statementNode(stmts[0]); name == "SelectStmt" {
			c.selectStmt(body, nil)
		}
	}
	return c, err
}

// selectStmt collects one SELECT scope. Set operations and CTEs are scopes of their own.
func (c *refCollector) selectStmt(body map[string]any, parent *refScope) {
	defer func(outer map[string]bool) { c.ctes = outer }(c.ctes)
	c.ctes = maps.Clone(c.ctes)
	with, _ := body["withClause"].(map[string]any)
	ctes := list(with["ctes"])
	if with["recursive"] == true {
		for _, n := range ctes {
			_, cte := node(n)
			c.ctes[str(cte["ctename"])] = true
		}
	}
	for _, n := range ctes {
		_, cte := node(n)
		if q, b := node(cte["ctequery"]); q == "SelectStmt" {
			c.selectStmt(b, nil)
		}
		// Without RECURSIVE, the name inside its own query is the table: WITH orders AS (SELECT * FROM orders).
		c.ctes[str(cte["ctename"])] = true
	}
	if left, ok := body["larg"].(map[string]any); ok { // a set operation
		right, _ := body["rarg"].(map[string]any)
		c.selectStmt(left, parent)
		c.selectStmt(right, parent)
		return
	}
	sc := &refScope{parent: parent}
	var quals, subs []any
	for _, f := range list(body["fromClause"]) {
		c.fromItem(f, sc, &quals, &subs)
	}
	for _, n := range slices.Concat(quals, subs, []any{body["whereClause"], body["havingClause"]}) {
		c.expr(n, UseOther, sc)
	}
	for _, s := range list(body["sortClause"]) {
		_, sb := node(s)
		c.expr(sb["node"], UseSort, sc)
	}
	c.nested(body["targetList"], sc)
}

// fromItem adds the relations of one FROM item to sc and queues JOIN conditions and subqueries.
func (c *refCollector) fromItem(n any, sc *refScope, quals, subs *[]any) {
	name, body := node(n)
	alias, _ := body["alias"].(map[string]any)
	rel := RelRef{Alias: str(alias["aliasname"])}
	switch name {
	case "JoinExpr":
		first := len(sc.rels)
		c.fromItem(body["larg"], sc, quals, subs)
		c.fromItem(body["rarg"], sc, quals, subs)
		*quals = append(*quals, body["quals"])
		c.natural = c.natural || body["isNatural"] == true
		for _, column := range names(body["usingClause"]) {
			for _, r := range sc.rels[first:] { // the parser gives no position for the column: take the one of the table before it
				c.refs = append(c.refs, ColumnRef{Column: column, Use: UseEq, Pos: int(firstLocation(body["rarg"])), Rels: []RelRef{r}})
			}
		}
		return
	case "RangeVar":
		rel.Schema, rel.Name = str(body["schemaname"]), str(body["relname"])
		if rel.Schema == "" && c.ctes[rel.Name] {
			rel = RelRef{Alias: cmp.Or(rel.Alias, rel.Name)}
		}
	case "RangeSubselect":
		*subs = append(*subs, body["subquery"])
	default:
		rel = RelRef{}
		*subs = append(*subs, n) // a function argument may hold a subquery
	}
	sc.rels = append(sc.rels, rel)
	c.rels = append(c.rels, rel)
}

// nested walks n only to find the SELECT scopes inside it; its column references are not collected.
func (c *refCollector) nested(n any, sc *refScope) {
	for _, child := range list(n) {
		c.nested(child, sc)
	}
	m, _ := n.(map[string]any)
	for name, child := range m {
		if body, ok := child.(map[string]any); ok && name == "SelectStmt" {
			c.selectStmt(body, sc)
		} else {
			c.nested(child, sc)
		}
	}
}

// expr collects the column references of a condition expression: a node under its name, the body of a node or a list.
// use is the use of a ColumnRef that is the expression itself.
func (c *refCollector) expr(n any, use Use, sc *refScope) {
	for _, child := range list(n) {
		c.expr(child, UseOther, sc)
	}
	m, _ := n.(map[string]any)
	for name, child := range m {
		body, _ := child.(map[string]any)
		switch name {
		case "ColumnRef":
			c.emit(body, use, sc)
		case "A_Expr":
			for _, side := range []any{body["lexpr"], body["rexpr"]} {
				u := UseOther
				if k, _ := node(side); k == "ColumnRef" {
					u = exprUse(body)
				}
				c.expr(side, u, sc)
			}
		case "BoolExpr":
			for _, a := range list(body["args"]) {
				c.expr(a, use, sc)
			}
		case "NullTest":
			u := UseOther
			if body["nulltesttype"] == "IS_NULL" {
				u = UseEq
			}
			c.expr(body["arg"], u, sc)
		case "SubLink":
			u := UseOther
			if body["subLinkType"] == "ANY_SUBLINK" {
				u = UseEq
			}
			c.expr(body["testexpr"], u, sc)
			c.expr(body["subselect"], UseOther, sc)
		case "SelectStmt":
			c.selectStmt(body, sc)
		default:
			c.expr(child, UseOther, sc)
		}
	}
}

// emit records a ColumnRef. A reference qualified with an unknown relation is dropped.
func (c *refCollector) emit(body map[string]any, use Use, sc *refScope) {
	parts := names(body["fields"])
	if len(parts) == 0 || len(parts) > 3 { // a star, or a name that starts with a database
		return
	}
	ref := ColumnRef{Column: parts[len(parts)-1], Use: use, Pos: int(location(body))}
	qualifier := parts[:len(parts)-1]
	if len(qualifier) == 0 {
		ref.Rels = slices.Clone(sc.rels)
	}
	for s := sc; s != nil && len(qualifier) > 0 && ref.Rels == nil; s = s.parent {
		if i := slices.IndexFunc(s.rels, func(r RelRef) bool { return matches(r, qualifier) }); i >= 0 {
			ref.Rels = []RelRef{s.rels[i]}
		}
	}
	c.refs = append(c.refs, ref)
}

// matches reports whether the qualifier (table or schema.table) designates r.
func matches(r RelRef, qual []string) bool {
	if len(qual) == 2 {
		return r.Alias == "" && r.Name != "" && r.Schema == qual[0] && r.Name == qual[1]
	}
	if r.Alias != "" {
		return r.Alias == qual[0]
	}
	return r.Name != "" && r.Name == qual[0]
}

// exprUse classifies an A_Expr by its kind and operator.
func exprUse(body map[string]any) Use {
	op := ""
	if parts := names(body["name"]); len(parts) > 0 {
		op = parts[len(parts)-1]
	}
	switch body["kind"] {
	case "AEXPR_OP", "AEXPR_OP_ANY", "AEXPR_IN":
		switch op {
		case "=":
			return UseEq
		case "<", "<=", ">", ">=":
			return UseRange
		}
	case "AEXPR_LIKE", "AEXPR_ILIKE":
		if op == "~~" || op == "~~*" {
			return UseRange
		}
	case "AEXPR_BETWEEN", "AEXPR_BETWEEN_SYM":
		return UseRange
	}
	return UseOther
}
