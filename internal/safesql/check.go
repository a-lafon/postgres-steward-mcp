package safesql

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Kind is the class of an accepted statement.
type Kind int

// The statement kinds. The zero Kind means "no single statement".
const (
	// Select is a SelectStmt (SELECT, VALUES, TABLE, set operations, WITH)
	// that can run inside DECLARE CURSOR.
	Select Kind = iota + 1
	// Explain is an EXPLAIN statement.
	Explain
	// Show is a SHOW statement.
	Show
	// Other is any other statement, or a SELECT with an INTO clause or a
	// data-modifying CTE. Only Classify returns it.
	Other
)

// Statement describes an accepted statement.
type Statement struct {
	Kind Kind
	// Analyze is true when Kind is Explain and the ANALYZE option is on.
	Analyze bool
	// Unresolved holds, in source order and without repeats, the function
	// calls that no name rule decided, then the names written as fields that
	// no name rule allowed. Gate settles them against the catalog before the
	// statement runs or is planned.
	Unresolved []FuncRef
}

// Executes reports whether running the statement evaluates its function
// calls. A plain EXPLAIN only plans, and the planner never folds a volatile
// function, so it evaluates none.
func (s Statement) Executes() bool {
	return s.Kind == Select || (s.Kind == Explain && s.Analyze)
}

const (
	errEmpty      = "restricted mode: empty query"
	errExplain    = "restricted mode: EXPLAIN is only allowed on SELECT, VALUES, TABLE or WITH … SELECT"
	errNotAllowed = "restricted mode: %s statements are not allowed (allowed: SELECT, VALUES, TABLE, WITH, EXPLAIN, SHOW)"
)

var (
	errMulti    = &ruleError{"multiple-statements", "restricted mode: only one statement per call is allowed"}
	errInto     = &ruleError{"select-into", "restricted mode: SELECT … INTO is not allowed"}
	errLocking  = &ruleError{"row-locking", "restricted mode: row locking (FOR UPDATE/SHARE) is not allowed"}
	errDataWith = &ruleError{"data-modifying-with", "restricted mode: data-modifying WITH (INSERT/UPDATE/DELETE/MERGE) is not allowed"}
)

// Refusal is an error that refuses a statement in restricted mode. Rule names the rule that did, for the call log:
// it never holds the statement, but it can end with a name the client wrote.
type Refusal interface {
	error
	Rule() string
}

// ruleError is a refusal that no caller has to tell from another.
type ruleError struct{ rule, msg string }

func (e *ruleError) Error() string { return e.msg }

// Rule implements Refusal.
func (e *ruleError) Rule() string { return e.rule }

// DeniedFuncError is the refusal of a function call the policy denies. It is
// a type, not a message, so that a caller can tell it from a refusal the
// access mode alone decides.
type DeniedFuncError struct{ Func string }

func (e *DeniedFuncError) Error() string {
	return fmt.Sprintf("restricted mode: function %s() is not allowed", e.Func)
}

// Rule implements Refusal.
func (e *DeniedFuncError) Rule() string { return "function:" + e.Func }

// ActivityError is the refusal of a relation or function that returns the
// query texts of other sessions. Like DeniedFuncError, unrestricted mode is
// what lifts it, so no caller should suggest that mode.
type ActivityError struct{ Name, Hint string }

func (e *ActivityError) Error() string {
	return fmt.Sprintf("restricted mode: %s is not allowed, since query texts carry the values of other sessions; %s",
		e.Name, e.Hint)
}

// Rule implements Refusal.
func (e *ActivityError) Rule() string { return "activity:" + e.Name }

// The tools that answer what a refused relation is read for. A count of sessions by state reads no query
// text, but telling it from a read of query in the parse tree is the analysis that missed field notation.
const (
	sessionsHint = "analyze_locks shows the lock waits and open transactions with literals and comments erased " +
		"from their queries, analyze_db_health counts the sessions"
	statementsHint = "get_top_queries shows them with literals and comments erased"
)

// activity maps the relations and functions that return other sessions' query texts, as path.Match
// patterns of a lowercase name in any schema, to the tools that answer what they are read for. The views
// and functions of pg_stat_statements, pg_stat_monitor and pg_qualstats share their names. The views of Citus
// show the sessions of every node.
var activity = []struct{ pattern, hint string }{
	{"pg_stat_activity", sessionsHint},
	{"pg_stat_get_activity", sessionsHint},
	{"pg_stat_get_backend_activity", sessionsHint},
	{"pg_stat_statements", statementsHint},
	{"pg_stat_monitor*", statementsHint},
	{"pg_qualstats*", statementsHint},
	{"citus_*stat_activity", sessionsHint},
	{"citus_lock_waits", sessionsHint},
	{"citus_stat_statements", statementsHint},
}

// activityRef returns the refusal of the first relation under n, or else of the first of calls, that activity
// names. calls holds the function calls and the names written as fields, which are refused on their name alone.
func activityRef(n any, calls []call) error {
	var names []string
	walk(n, func(key string, body map[string]any) {
		if key == "RangeVar" {
			names = append(names, str(body["relname"]))
		}
	})
	for _, c := range calls {
		names = append(names, c.Name)
	}
	for _, name := range names {
		for _, a := range activity {
			if match(a.pattern, strings.ToLower(name)) {
				return &ActivityError{Name: name, Hint: a.hint}
			}
		}
	}
	return nil
}

// Check accepts sql only when it is exactly one SELECT-like statement (see
// the sql-safety spec) whose every function call p allows and that reads no
// other session's query text. The error text is the message returned to the client.
func Check(sql string, p *Policy) (Statement, error) {
	if p == nil {
		return Statement{}, errors.New("safesql: nil policy")
	}
	stmts, err := parseStatements(sql)
	switch {
	case err != nil:
		return Statement{}, err
	case len(stmts) == 0:
		return Statement{}, errors.New(errEmpty)
	case len(stmts) > 1:
		return Statement{}, errMulti
	}
	name, body := statementNode(stmts[0])
	st := Statement{Kind: kinds[name]}
	switch st.Kind {
	case 0:
		words := statementWords(name)
		return Statement{}, &ruleError{"statement:" + words, fmt.Sprintf(errNotAllowed, words)}
	case Explain:
		if inner, _ := node(body["query"]); inner != "SelectStmt" {
			return Statement{}, &ruleError{"statement:EXPLAIN " + statementWords(inner), errExplain}
		}
		st.Analyze = explainAnalyze(body)
	}
	switch into, lock, dml := scanSelect(stmts[0]); {
	case into:
		return Statement{}, errInto
	case lock:
		return Statement{}, errLocking
	case dml:
		return Statement{}, errDataWith
	}
	calls := append(funcCalls(stmts[0]), implicitCalls(stmts[0])...)
	seen := map[FuncRef]bool{} // not a joined name: "a.b".c and a."b.c" are two functions
	for _, c := range calls {
		v := p.decide(c.FuncRef)
		if c.Implicit {
			// A name written as a field calls a function only when there is no field of that name, which the catalog
			// alone tells: the gate refuses it when it reaches a function these rules or the gate would refuse.
			c.Denied = v == denied
		} else if v == denied {
			return Statement{}, &DeniedFuncError{Func: c.Full}
		}
		if v != allowed && !seen[c.FuncRef] {
			seen[c.FuncRef] = true
			st.Unresolved = append(st.Unresolved, c.FuncRef)
		}
	}
	if err := activityRef(stmts[0], calls); err != nil {
		return Statement{}, err
	}
	return st, nil
}

// kinds gives the Kind of the statement nodes that restricted mode allows.
var kinds = map[string]Kind{"SelectStmt": Select, "ExplainStmt": Explain, "VariableShowStmt": Show}

// Classify parses sql and reports how many statements it holds and, when
// there is exactly one, its Kind (zero otherwise). It applies no statement or
// function rule: it fails only on syntax errors.
func Classify(sql string) (count int, kind Kind, err error) {
	stmts, err := parseStatements(sql)
	if err != nil || len(stmts) != 1 {
		return len(stmts), 0, err
	}
	name, _ := statementNode(stmts[0])
	kind = cmp.Or(kinds[name], Other)
	if into, _, dml := scanSelect(stmts[0]); kind == Select && (into || dml) {
		kind = Other
	}
	return 1, kind, nil
}

// statementSQL spells the statement nodes whose name, cut into words, does not read as the SQL that produces them.
var statementSQL = map[string]string{
	"CreateStmt": "CREATE TABLE", "IndexStmt": "CREATE INDEX", "ViewStmt": "CREATE VIEW", "RuleStmt": "CREATE RULE",
	"CreateSeqStmt": "CREATE SEQUENCE", "AlterSeqStmt": "ALTER SEQUENCE", "CreateTrigStmt": "CREATE TRIGGER",
	"CreatedbStmt": "CREATE DATABASE", "DropdbStmt": "DROP DATABASE", "CreatePLangStmt": "CREATE LANGUAGE",
	"DefineStmt": "CREATE AGGREGATE, OPERATOR or TYPE", "RefreshMatViewStmt": "REFRESH MATERIALIZED VIEW",
	"RenameStmt": "ALTER … RENAME", "VariableSetStmt": "SET or RESET", "TransactionStmt": "transaction control",
	"CheckPointStmt": "CHECKPOINT", "ClosePortalStmt": "CLOSE", "GrantStmt": "GRANT or REVOKE",
	"GrantRoleStmt": "GRANT or REVOKE", "VacuumStmt": "VACUUM or ANALYZE",
}

// statementWords names a refused statement node in SQL words, since the node name is not what the user wrote:
// DeleteStmt reads DELETE, AlterTableStmt ALTER TABLE.
func statementWords(name string) string {
	if s, ok := statementSQL[name]; ok {
		return s
	}
	return strings.ToUpper(capital.ReplaceAllString(strings.TrimSuffix(name, "Stmt"), " $0"))
}

// capital is a capital letter inside a node name.
var capital = regexp.MustCompile(`\B[A-Z]`)

// parseStatements parses sql and returns the raw statements.
func parseStatements(sql string) ([]any, error) {
	tree, err := parse(sql)
	return list(tree["stmts"]), err
}

// statementNode returns the node name and body of a RawStmt entry.
func statementNode(raw any) (string, map[string]any) {
	m, _ := raw.(map[string]any)
	return node(m["stmt"])
}

// node unpacks a {"NodeName": {...}} wrapper.
func node(n any) (string, map[string]any) {
	m, _ := n.(map[string]any)
	for k, v := range m {
		body, _ := v.(map[string]any)
		return k, body
	}
	return "", nil
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// names returns the texts of a list of String nodes, the parts of a qualified name, or nil when another node, such as
// the star of t.*, is among them.
func names(v any) []string {
	var parts []string
	for _, n := range list(v) {
		kind, s := node(n)
		if kind != "String" {
			return nil
		}
		parts = append(parts, str(s["sval"]))
	}
	return parts
}

// walk calls fn for every value of the tree that is an object, with the key
// that holds it: a node wrapper key ("FuncCall") or a field name.
func walk(n any, fn func(key string, body map[string]any)) {
	switch v := n.(type) {
	case map[string]any:
		for k, c := range v {
			if body, ok := c.(map[string]any); ok {
				fn(k, body)
			}
			walk(c, fn)
		}
	case []any:
		for _, c := range v {
			walk(c, fn)
		}
	}
}

// scanSelect looks, at every nesting level under n, for INTO clauses,
// locking clauses and data-modifying CTEs.
func scanSelect(n any) (into, lock, dml bool) {
	walk(n, func(key string, body map[string]any) {
		switch key {
		case "SelectStmt", "larg", "rarg": // the last two are the branches of a UNION, INTERSECT or EXCEPT
			into = into || body["intoClause"] != nil
			lock = lock || len(list(body["lockingClause"])) > 0
		case "CommonTableExpr":
			switch q, _ := node(body["ctequery"]); q {
			case "InsertStmt", "UpdateStmt", "DeleteStmt", "MergeStmt":
				dml = true
			}
		}
	})
	return into, lock, dml
}

// explainAnalyze reads the boolean value of the ANALYZE option of an
// ExplainStmt body. Unreadable values count as true: it is the cautious side.
func explainAnalyze(body map[string]any) bool {
	on := false
	for _, o := range list(body["options"]) {
		if _, def := node(o); def["defname"] == "analyze" || def["defname"] == "analyse" {
			on = optionBool(def["arg"])
		}
	}
	return on
}

// optionBool mirrors Postgres' boolean option parsing; no argument means on.
func optionBool(arg any) bool {
	kind, v := node(arg)
	switch kind {
	case "Integer":
		i, _ := v["ival"].(float64)
		return i != 0
	case "String":
		switch s := strings.ToLower(str(v["sval"])); {
		case s == "":
			return true
		case strings.HasPrefix("false", s), strings.HasPrefix("no", s), s == "off", s == "of", s == "0":
			return false
		}
	}
	return true
}
