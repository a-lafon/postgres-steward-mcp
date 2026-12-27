package schema

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/a-lafon/postgres-steward-mcp/internal/config"
	"github.com/a-lafon/postgres-steward-mcp/internal/format"
)

// row is a line of a listing.
type row interface {
	// cells returns its texts, the name first and "" for a NULL, and whether the role may read what it names.
	cells() ([]string, access)
}

func (r schemaRow) cells() ([]string, access) {
	return []string{r.Name, r.Owner, r.Type, integer(r.Tables)}, r.access
}

func (r tableRow) cells() ([]string, access) {
	rows := ""
	if r.Rows != nil {
		rows = "~" + format.Approx(*r.Rows)
	}
	return []string{r.Name, r.Kind, rows, format.Size(r.Size)}, r.access
}

func (r viewRow) cells() ([]string, access) { return []string{r.Name, r.Kind}, r.access }

func (r sequenceRow) cells() ([]string, access) {
	used := ""
	if r.LastValue != nil {
		used = sequenceUsed(*r.LastValue, r.MinValue, r.MaxValue, r.Increment)
	}
	return []string{r.Name, r.DataType, integer(r.LastValue), integer(&r.MaxValue), used}, access{Readable: true}
}

func (r extensionRow) cells() ([]string, access) {
	return []string{r.Name, r.Version, r.Schema, yesNo(r.Relocatable)}, access{Readable: true}
}

func integer(n *int64) string {
	if n == nil {
		return ""
	}
	return strconv.FormatInt(*n, 10)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// renderList writes rows as a table. noun names one of them.
func renderList[T row](rows []T, noun string, columns []string, cfg *config.Config, elapsed time.Duration) (string, error) {
	t := format.Table{Columns: columns, Limit: cfg.MaxRows}
	var unreadable []string
	var role string
	for i, r := range rows {
		texts, a := r.cells()
		if !a.Readable && i < cfg.MaxRows { // the row past the limit is not shown
			unreadable, role = append(unreadable, texts[0]), a.Role
		}
		line := make([]format.Cell, len(texts))
		for j, s := range texts {
			if s != "" {
				line[j] = format.Cell(s)
			}
		}
		t.Rows = append(t.Rows, line)
	}
	t.Prefix = unreadableNote(noun, role, unreadable)
	return format.Render(t, cfg.MaxBytes, cfg.MaxCell, elapsed)
}

// maxUnreadableNames caps the names listed in the unreadable note.
const maxUnreadableNames = 5

// unreadableNote is the Prefix line naming the listed objects the role cannot read, or "" when all are readable.
func unreadableNote(noun, role string, names []string) string {
	if len(names) == 0 {
		return ""
	}
	// Names belong to other roles: escape them like a column name so none can add a line (a forged footer).
	var shown []string
	for _, n := range names[:min(len(names), maxUnreadableNames)] {
		shown = append(shown, format.Field(n))
	}
	if len(names) > maxUnreadableNames {
		shown = append(shown, "…")
	}
	return fmt.Sprintf("-- %s not readable by %s: %s", format.Count(len(names), noun, noun+"s"), format.Field(role), strings.Join(shown, ", "))
}
