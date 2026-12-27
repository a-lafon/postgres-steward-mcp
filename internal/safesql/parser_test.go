package safesql

import (
	"strings"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

// A statement nested deeply enough to overflow the stack of the parser is refused before it is parsed, and the parser
// still answers after it. A long flat one passes.
func TestNesting(t *testing.T) {
	const many = 8_000
	r := strings.Repeat
	for _, sql := range []string{
		"SELECT 1" + r("+1", many), "SELECT " + r("- ", many) + "a", "SELECT " + r("NOT ", many) + "true", "SELECT 1" + r("::int", many),
		"SELECT 1 FROM t" + r(" CROSS JOIN t", many), "SELECT 1" + r(" UNION SELECT 1, 2", many), "SELECT a" + r(" COLLATE x", many),
		"SELECT " + r("CASE WHEN a OR b THEN ", many) + "1" + r(" END", many), "SELECT a" + r(" IS NULL", many),
		r("SELECT (", 3000) + "1" + r(")", 3000), r("SELECT (", many), "SELECT ARRAY" + r("[", many) + r("]", many),
		"SELECT " + r("x[", 3999) + "1" + r("]", 3999), "SELECT f(1, 2) FROM t WHERE (a = 1) AND (b IN (1" + r("+1", many) + "))",
	} {
		_, err := parse(sql)
		test.Equal(t, err, error(errNested), sql[:40])
	}
	for _, sql := range []string{
		"SELECT 1 WHERE a IN (1" + r(", 1", many) + ")", "SELECT 1 WHERE a = 1" + r(" OR a = 1", many),
		"INSERT INTO t VALUES (1)" + r(", (- 1, 'x'::text, now(), NULL)", many), "SELECT 1" + r(" + 1", 1900),
		"SELECT 1 WHERE (a = 1 AND b IS NULL)" + r(" OR (a > 1 AND NOT b)", many),
	} {
		_, err := parse(sql)
		test.NoErr(t, err)
	}
}
