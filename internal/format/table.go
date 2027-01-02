package format

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Cell is the Postgres text value of one field; nil means NULL.
type Cell []byte

// Table is a result set ready to render.
type Table struct {
	Columns []string
	Rows    [][]Cell // at most Limit rows
	More    bool     // the caller fetched Limit+1 rows and got the extra one
	Limit   int
	// Shortened marks, per row and column, the cells the caller already cut with Cut; the footer counts them
	// like the ones Render cuts itself. A missing row or column means not cut.
	Shortened [][]bool
	Prefix    string // lines written before the table, counted in the byte budget
	// Caps holds, per column, a cell limit that replaces the maxCell given to Render; 0 or a missing entry keeps maxCell.
	Caps []int
	// CellLimit is the highest max_cell a caller may ask for; when above the maxCell given to Render, a shortened
	// cell adds a footer line naming the columns and saying how to read more. 0 for tools without max_cell.
	CellLimit int
	// ByteLimit is the limit a truncation footer names, when the maxBytes given to Render is only the share of
	// it left to this table by the others of the same result. 0 names maxBytes.
	ByteLimit int
	// Refine is the footer line that follows a truncation, for a tool whose caller writes no SQL; "" advises
	// refining the query.
	Refine string
}

// refineSQL is the footer line that follows a truncation by default.
const refineSQL = "-- Refine with WHERE, LIMIT or an aggregate to see the rest."

// controls writes CR, LF and tab as \r, \n and \t.
var controls = strings.NewReplacer("\r", `\r`, "\n", `\n`, "\t", `\t`)

// escape writes CR, LF and tab as \r, \n and \t. A backslash is doubled when it is followed by n, r, t, a
// backslash, CR, LF or tab, so that decoding (\\ to \, \n \r \t to the control characters, any other \ literal)
// restores the value. Other backslashes (bytea \x, paths) are left alone.
func escape(s string) string {
	var b strings.Builder
	for i := range len(s) {
		if i > 0 && s[i-1] == '\\' && strings.IndexByte("nrt\\\r\n\t", s[i]) >= 0 {
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	return controls.Replace(b.String())
}

// OneLine writes CR, LF and tab as \r, \n and \t, so that a name or a definition of the database cannot forge another line
// of a report. Unlike escape it leaves backslashes alone: a definition reads as it was written.
func OneLine(s string) string { return controls.Replace(s) }

// Field escapes and quotes s like a cell, so that a name written inside a line of text cannot forge another line. The
// quotes are for a text that contains a comma or a quote, starts or ends with a space, is empty, or is exactly \N.
func Field(s string) string {
	s = escape(s)
	if s == "" || s == `\N` || strings.ContainsAny(s, `,"`) || s[0] == ' ' || s[len(s)-1] == ' ' {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}

// CSVLine renders fields as one CSV line with the escaping and quoting of Render, ending with a newline.
// Callers that build a small table of their own use it instead of a second CSV writer.
func CSVLine(fields ...string) string {
	out := make([]string, len(fields))
	for i, f := range fields {
		out[i] = Field(f)
	}
	return strings.Join(out, ",") + "\n"
}

// Count writes n with its unit: "1 index", "3 indexes".
func Count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// line renders row i and returns it with the indexes of its shortened cells.
func (t Table) line(i, maxCell int) (text string, shortened []int) {
	fields := make([]string, len(t.Rows[i]))
	for j, c := range t.Rows[i] {
		limit := maxCell
		if j < len(t.Caps) && t.Caps[j] > 0 {
			limit = t.Caps[j]
		}
		kept, cut := Cut(c, limit)
		fields[j] = Field(string(kept))
		if c == nil {
			fields[j] = `\N`
		}
		if cut || i < len(t.Shortened) && j < len(t.Shortened[i]) && t.Shortened[i][j] {
			shortened = append(shortened, j)
		}
	}
	return strings.Join(fields, ",") + "\n", shortened
}

// Render writes the table as CSV followed by its footer. The whole text, prefix and footer included, stays
// within maxBytes: rendering stops before the first row that would exceed the budget.
func Render(t Table, maxBytes, maxCell int, d time.Duration) (string, error) {
	if t.Limit <= 0 {
		t.Limit = len(t.Rows)
	}
	if len(t.Rows) > t.Limit {
		t.Rows, t.More = t.Rows[:t.Limit], true
	}
	if t.ByteLimit <= 0 {
		t.ByteLimit = maxBytes
	}

	shortened := 0
	var names []string // the columns with a shortened cell
	// footer returns the footer of a text that stops after n rows.
	footer := func(n int) string {
		s := "-- " + Count(n, "row", "rows")
		refine := cmp.Or(t.Refine, refineSQL) + "\n"
		switch {
		case n < len(t.Rows):
			s += fmt.Sprintf(", truncated (%d-byte limit)", t.ByteLimit)
		case t.More:
			s += fmt.Sprintf(", truncated (more than %d)", t.Limit)
		default:
			refine = ""
		}
		cells, hint := Count(shortened, "cell", "cells")+" shortened", ""
		switch {
		case shortened > 0 && t.CellLimit > maxCell:
			// Escaped: a newline in a column alias must not forge a footer line.
			hint = fmt.Sprintf("-- %s (%s); pass max_cell (up to %d) to read more\n", cells, escape(strings.Join(names, ", ")), t.CellLimit)
		case shortened > 0:
			s += ", " + cells
		}
		return s + ", " + Duration(d) + "\n" + hint + refine
	}

	var b strings.Builder
	b.WriteString(t.Prefix)
	if t.Prefix != "" && !strings.HasSuffix(t.Prefix, "\n") {
		b.WriteByte('\n')
	}
	b.WriteString(CSVLine(t.Columns...))
	end := footer(0) // the footer of what b holds
	if b.Len()+len(end) > maxBytes {
		return "", fmt.Errorf("result header alone exceeds --max-bytes (%d bytes); select fewer columns", b.Len())
	}
	for i := range t.Rows {
		line, cut := t.line(i, maxCell)
		shortened += len(cut)
		for _, j := range cut {
			if j < len(t.Columns) && !slices.Contains(names, t.Columns[j]) {
				names = append(names, t.Columns[j])
			}
		}
		next := footer(i + 1)
		if b.Len()+len(line)+len(next) > maxBytes {
			break
		}
		b.WriteString(line)
		end = next
	}
	return b.String() + end, nil
}

// Fit joins lines into a text of at most maxBytes-reserve bytes, reserve being what the caller adds to it. When they
// do not all fit, it keeps the first ones that do and ends with a line that names maxBytes.
func Fit(lines []string, maxBytes, reserve int) string {
	if s := strings.Join(lines, "\n"); len(s) <= maxBytes-reserve {
		return s
	}
	last := fmt.Sprintf("-- truncated (%d-byte limit)", maxBytes)
	size, kept := len(last), 0
	for _, l := range lines {
		if size += len(l) + 1; size > maxBytes-reserve {
			break
		}
		kept++
	}
	return strings.Join(append(lines[:kept:kept], last), "\n")
}

// RenderTag renders the footer of a statement that returns no rows: "-- UPDATE 3, 3 ms".
func RenderTag(tag string, d time.Duration) string {
	return "-- " + tag + ", " + Duration(d) + "\n"
}
