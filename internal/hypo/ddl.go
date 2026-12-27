package hypo

import (
	"cmp"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	maxColumns = 32
	plainName  = `[A-Za-z_][A-Za-z0-9_$]*`
)

var (
	accessMethod = regexp.MustCompile(`^` + plainName + `$`)
	// identifier matches the first identifier of a chain, double-quoted or plain, and the dot or the end after it.
	identifier = regexp.MustCompile(`^(?:"((?:[^"]|"")+)"|(` + plainName + `))(\.|$)`)
)

// splitName parses an identifier or a dot-separated chain of them, each plain or double-quoted.
// Unquoted parts are folded to lower case, as Postgres does.
func splitName(s string) (parts []string, ok bool) {
	for more := true; more; {
		m := identifier.FindStringSubmatch(s)
		if m == nil {
			return nil, false
		}
		// One of the two forms is empty.
		parts = append(parts, strings.ReplaceAll(m[1], `""`, `"`)+strings.ToLower(m[2]))
		s, more = s[len(m[0]):], m[3] == "."
	}
	return parts, true
}

// Validate checks the definitions of idxs without touching the database.
func Validate(idxs []Index) error {
	for _, idx := range idxs {
		if _, err := ddl(idx); err != nil {
			return err
		}
	}
	return nil
}

// ddl validates idx and returns its CREATE INDEX text, with every identifier quoted.
func ddl(idx Index) (string, error) {
	invalid := func(format string, args ...any) (string, error) {
		return "", fmt.Errorf("invalid hypothetical index: "+format, args...)
	}
	table, ok := splitName(idx.Table)
	if !ok || len(table) > 2 {
		return invalid("table %q is not a valid [schema.]name", idx.Table)
	}
	switch n := len(idx.Columns); {
	case n == 0:
		return invalid("columns must not be empty")
	case n > maxColumns:
		return invalid("too many columns (max %d)", maxColumns)
	}
	cols := make([]string, len(idx.Columns))
	for i, c := range idx.Columns {
		p, ok := splitName(c)
		if !ok || len(p) != 1 {
			return invalid("column %q is not a valid identifier", c)
		}
		cols[i] = pgx.Identifier(p).Sanitize()
	}
	using := cmp.Or(idx.Using, "btree")
	if !accessMethod.MatchString(using) {
		return invalid("using %q is not a valid access method name", using)
	}
	return fmt.Sprintf("CREATE INDEX ON %s USING %s (%s)", pgx.Identifier(table).Sanitize(), strings.ToLower(using), strings.Join(cols, ", ")), nil
}
