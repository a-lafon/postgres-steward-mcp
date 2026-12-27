package safesql

import (
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

func TestEraseLiterals(t *testing.T) {
	for sql, want := range map[string]string{
		"":                                  "",
		"ALTER ROLE app PASSWORD 'hunter2'": "ALTER ROLE app PASSWORD $1",
		"SELECT * FROM users WHERE email = 'a@b.c' AND age > 42 AND score < 1.5":             "SELECT * FROM users WHERE email = $1 AND age > $2 AND score < $3",
		"COPY (SELECT * FROM users WHERE name = 'Bob') TO STDOUT":                            "COPY (SELECT * FROM users WHERE name = $1) TO STDOUT",
		"SELECT now() - interval '1 day'":                                                    "SELECT now() - interval $1",
		"SELECT * FROM t WHERE a = $1 AND b = 'x' AND c = $3":                                "SELECT * FROM t WHERE a = $1 AND b = $4 AND c = $3",
		`SELECT E'x\'y', $$dollar$$, $t$tag$t$, U&'d0061', x'ff', b'01', 'a' 'b', 1e5, 0x1F`: "SELECT $1, $2, $3, $4, $5, $6, $7 $8, $9, $10",
		"SELECT 1 /* user=alice@example.com */ FROM t -- token abc\nWHERE id = 2":            "SELECT $1 FROM t WHERE id = $2",
		"SELECT a,\n\t b\r\nFROM t":                                                          "SELECT a, b FROM t",
		`SELECT "Email" FROM "Users"`:                                                        `SELECT "Email" FROM "Users"`,
		"SELECT * FROM t WHERE a = $1 LIMIT $2":                                              "SELECT * FROM t WHERE a = $1 LIMIT $2",
		"<insufficient privilege>":                                                           "<insufficient privilege>",
		// track_activity_query_size cuts texts in bytes: what follows the cut is unreadable, what precedes is kept.
		"SELECT * FROM users WHERE email = 'alice@exa":   "SELECT * FROM users WHERE email = …",
		"SELECT 'été', * FROM t WHERE n = 'Zoé Mart":     "SELECT $1, * FROM t WHERE n = …",
		"SELECT * FROM t WHERE id = 7 /* user=alice@exa": "SELECT * FROM t WHERE id = $1 …",
		"SELECT $$secret val":                            "SELECT …",
		`SELECT 1 AS "half`:                              "SELECT $1 AS …",
		// With standard_conforming_strings off, \' does not end a plain string: the value would follow as names.
		`ALTER ROLE app PASSWORD 'ab\'secret-pw'`:                     "ALTER ROLE app PASSWORD …",
		`SELECT 'x', 1 FROM t WHERE n = 'O\'Brien secret' AND id = 2`: "SELECT $1, $2 FROM t WHERE n = …",
		// Read with it off, the string ends early and the next string starts where this lexer sees names.
		`SELECT 'O\'', name FROM t WHERE c = 'secret 4111'`: "SELECT …",
		"SELECT 'a'\n'b\\' secret '":                        "SELECT …",
		`SELECT 'a\\\' secret', 1`:                          "SELECT …",
		`SELECT 'a\\', 1`:                                   "SELECT $1, $2",
		`SELECT * FROM t WHERE c ~ '^\d+$'`:                 "SELECT * FROM t WHERE c ~ $1",
		`SELECT E'O\'Brien', 2`:                             "SELECT $1, $2",
		// The lexer refuses these without a usable position, or after the cut: nothing of the text is shown.
		`SELECT E'zq7x \xff' FROM t`:   Unreadable,
		`SELECT E'zq7x \uD800' FROM t`: Unreadable,
	} {
		test.Equal(t, EraseLiterals(sql), want, sql)
	}
}
