// Package safesql decides whether one SQL statement may run in restricted
// mode. It parses the statement with libpg_query and checks the statement
// type and every function call against a Policy, without a database. Gate is
// the one exception: the calls no name rule settles are resolved against
// pg_proc, inside the transaction that is about to run the statement.
package safesql

import (
	"encoding/json"
	"fmt"
	"reflect"
	"runtime/debug"
	"slices"
	"sync"

	pgquery "github.com/wasilibs/go-pgquery"
)

// Warm starts the parser initialization (the WASM module compilation) in the
// background and returns at once. It is idempotent and safe for concurrent
// use; Check and Classify wait for the initialization instead of starting
// another one.
func Warm() { go warm() }

var warm = sync.OnceFunc(func() {
	_, _ = pgquery.ParseToJSON("SELECT 1")
	// Compiling the WASM module peaks at ~250 MB of Go heap that is garbage
	// afterwards; hand it back to the OS once.
	debug.FreeOSMemory()
})

// parseError is a syntax error reported by the parser. Pos is the 1-based
// character position, or 0 when the parser reports none.
type parseError struct {
	Msg string
	Pos int
}

func (e *parseError) Error() string {
	if e.Pos == 0 {
		return "syntax error: " + e.Msg
	}
	return fmt.Sprintf("syntax error: %s (position %d)", e.Msg, e.Pos)
}

// maxNesting is how deep a statement may nest. libpg_query recurses on the tree, and overflows the stack of its WASM
// build, which panics: 4,000 levels of x[x[…]] are enough. Recovering would not do: go-pgquery gives the broken instance to
// a later call.
const maxNesting = 2000

var errNested = fmt.Errorf("statement nested too deeply: more than %d operators and keywords in a row; "+
	"split it, or write a long list as IN (…) or VALUES", maxNesting)

// nesting returns an upper bound of the depth of the tree: the tokens of a pair of brackets that can each add a level,
// plus the deepest pair inside it. The others make flat lists, or cannot be chained without brackets, like "=".
func nesting(toks []scanToken) int {
	type pair struct{ own, inner int }
	open := []pair{{}}
	for _, t := range toks {
		top := &open[len(open)-1]
		switch t.Kind {
		case "ASCII_40", "ASCII_91": // ( [
			open = append(open, pair{own: 1})
		case "ASCII_41", "ASCII_93": // ) ]
			if len(open) > 1 {
				open = open[:len(open)-1]
				up := &open[len(open)-1]
				up.inner = max(up.inner, top.own+top.inner)
			}
		case "IDENT", "PARAM", "ICONST", "FCONST", "SCONST", "BCONST", "XCONST", "USCONST", "UIDENT", "SQL_COMMENT", "C_COMMENT",
			"AND", "OR", "ASCII_44", "ASCII_46", "ASCII_59", // , . ;
			"ASCII_60", "ASCII_61", "ASCII_62", "LESS_EQUALS", "GREATER_EQUALS", "NOT_EQUALS": // < = >
		default:
			top.own++
		}
	}
	depth := 0 // brackets left open are a syntax error, but the parser reads them first
	for _, p := range slices.Backward(open) {
		depth = p.own + max(p.inner, depth)
	}
	return depth
}

// parse returns the libpg_query tree of sql, decoded as map[string]any and
// []any. Parser failures come back as *parseError.
func parse(sql string) (map[string]any, error) {
	warm()
	if len(sql) > maxNesting { // a level takes at least one byte
		if toks, err := scan(sql); err == nil && nesting(toks) > maxNesting {
			return nil, errNested
		}
	}
	raw, err := pgquery.ParseToJSON(sql)
	if err != nil {
		return nil, &parseError{Msg: err.Error(), Pos: cursorPos(err)}
	}
	var tree map[string]any
	if err := json.Unmarshal([]byte(raw), &tree); err != nil {
		return nil, fmt.Errorf("decode parse tree: %w", err)
	}
	return tree, nil
}

// scanToken is one lexical token of a SQL text. Start and End are byte offsets; Kind is the lexer token name
// (IDENT, PARAM, ICONST, SCONST, ASCII_40 for "(", C_COMMENT, ...); Keyword is the keyword class of the token
// (NO_KEYWORD, UNRESERVED_KEYWORD, COL_NAME_KEYWORD, TYPE_FUNC_NAME_KEYWORD or RESERVED_KEYWORD).
type scanToken struct {
	Start, End    int
	Kind, Keyword string
}

// scan runs the lexer of the parser on sql. Strings, quoted identifiers, dollar quotes and comments are single
// tokens, so no caller has to re-implement the lexical rules. Lexer failures come back as *parseError.
func scan(sql string) ([]scanToken, error) {
	warm()
	res, err := pgquery.Scan(sql)
	if err != nil {
		return nil, &parseError{Msg: err.Error(), Pos: cursorPos(err)}
	}
	toks := make([]scanToken, len(res.Tokens))
	for i, t := range res.Tokens {
		toks[i] = scanToken{int(t.Start), int(t.End), t.Token.String(), t.KeywordKind.String()}
	}
	return toks, nil
}

// cursorPos reads the Cursorpos field of the parser's error. Its type lives
// in an internal package of the parser, so reflection is the only way to
// reach it without importing it.
func cursorPos(err error) int {
	v := reflect.Indirect(reflect.ValueOf(err))
	if v.Kind() != reflect.Struct {
		return 0
	}
	if f := v.FieldByName("Cursorpos"); f.IsValid() && f.CanInt() {
		return int(f.Int())
	}
	return 0
}
