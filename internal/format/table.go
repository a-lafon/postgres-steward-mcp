package format

import (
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

// csvField quotes s when it contains a comma or a quote, starts or ends with a space, is empty, or is exactly \N.
func csvField(s string) string {
	if s == "" || s == `\N` || strings.ContainsAny(s, `,"`) || s[0] == ' ' || s[len(s)-1] == ' ' {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}

// escape writes CR, LF and tab as \r, \n and \t. A backslash is doubled when it is followed by n, r, t, a
// backslash, CR, LF or tab, so that decoding (\\ to \, \n \r \t to the control characters, any other \ literal)
// restores the value. Other backslashes (bytea \x, paths) are left alone.
func escape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '\r':
			b.WriteString(`\r`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\\':
			if i+1 < len(s) && strings.IndexByte("nrt\\\r\n\t", s[i+1]) >= 0 {
				b.WriteByte('\\')
			}
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// cellText renders one cell: NULL, shortening, escaping, then quoting.
func cellText(c Cell, maxCell int) (text string, shortened bool) {
	if c == nil {
		return `\N`, false
	}
	s, shortened := shorten(string(c), maxCell)
	return Field(s), shortened
}

// Field escapes and quotes s like a cell, so that a name written inside a line of text cannot forge another line.
func Field(s string) string { return csvField(escape(s)) }

// CSVLine renders fields as one CSV line with the escaping and quoting of Render, ending with a newline.
// Callers that build a small table of their own use it instead of a second CSV writer.
func CSVLine(fields ...string) string {
	out := make([]string, len(fields))
	for i, f := range fields {
		out[i] = Field(f)
	}
	return strings.Join(out, ",") + "\n"
}

// cap returns the cell limit of column j.
func (t Table) cap(j, maxCell int) int {
	if j < len(t.Caps) && t.Caps[j] > 0 {
		return t.Caps[j]
	}
	return maxCell
}

// footer builds the footer lines. trunc is "" when the result is complete.
func footer(rows int, trunc string, shortened int, hit []string, cellLimit int, d time.Duration, refine string) string {
	parts := []string{Count(rows, "row", "rows")}
	if trunc != "" {
		parts = append(parts, trunc)
	}
	hint := shortened > 0 && cellLimit > 0 // the hint line counts the shortened cells instead of the first line
	if shortened > 0 && !hint {
		parts = append(parts, Count(shortened, "cell", "cells")+" shortened")
	}
	parts = append(parts, Duration(d))
	s := "-- " + strings.Join(parts, ", ") + "\n"
	if hint {
		names := make([]string, len(hit))
		for i, h := range hit {
			names[i] = escape(h) // a newline in a column alias must not forge a footer line
		}
		s += fmt.Sprintf("-- %s shortened (%s); pass max_cell (up to %d) to read more\n", Count(shortened, "cell", "cells"), strings.Join(names, ", "), cellLimit)
	}
	if trunc != "" {
		s += refine + "\n"
	}
	return s
}

// Count writes n with its unit: "1 index", "3 indexes".
func Count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// Render writes the table as CSV followed by its footer. The whole text, prefix and footer included, stays
// within maxBytes: rendering stops before the first row that would exceed the budget.
func Render(t Table, maxBytes, maxCell int, d time.Duration) (string, error) {
	prefix := t.Prefix
	if prefix != "" && !strings.HasSuffix(prefix, "\n") {
		prefix += "\n"
	}
	header := CSVLine(t.Columns...)

	rows, more := t.Rows, t.More
	if t.Limit > 0 && len(rows) > t.Limit {
		rows, more = rows[:t.Limit], true
	}
	limit := t.Limit
	if limit <= 0 {
		limit = len(rows)
	}
	named := maxBytes
	if t.ByteLimit > 0 {
		named = t.ByteLimit
	}
	byBytes := fmt.Sprintf("truncated (%d-byte limit)", named)
	moreThan := fmt.Sprintf("truncated (more than %d)", limit)

	refine := t.Refine
	if refine == "" {
		refine = refineSQL
	}
	// The header must leave room for the longest footer it can need: an empty result, or none of the rows fitting.
	cellLimit := t.CellLimit
	if maxCell >= cellLimit {
		cellLimit = 0
	}
	needed := footer(0, "", 0, nil, 0, d, refine)
	if len(rows) > 0 || more {
		needed = footer(0, byBytes, 0, nil, 0, d, refine)
	}
	if len(prefix)+len(header)+len(needed) > maxBytes {
		return "", fmt.Errorf("result header alone exceeds --max-bytes (%d bytes); select fewer columns", len(prefix)+len(header))
	}

	var b strings.Builder
	b.WriteString(prefix)
	b.WriteString(header)
	shortened, written := 0, 0
	var hit []string // columns with a shortened cell, in column order, among the rows written
	for i, row := range rows {
		var line strings.Builder
		cellsShortened := 0
		rowHit := hit
		for j, c := range row {
			text, short := cellText(c, t.cap(j, maxCell))
			if i < len(t.Shortened) && j < len(t.Shortened[i]) && t.Shortened[i][j] {
				short = true
			}
			if j > 0 {
				line.WriteByte(',')
			}
			line.WriteString(text)
			if short {
				cellsShortened++
				if j < len(t.Columns) && !slices.Contains(rowHit, t.Columns[j]) {
					// The capped slice forces a copy, so a dropped row cannot change hit.
					rowHit = append(rowHit[:len(rowHit):len(rowHit)], t.Columns[j])
				}
			}
		}
		line.WriteByte('\n')

		// The footer that would end the output if this row were the last one.
		last := i == len(rows)-1
		var f string
		switch {
		case !last:
			f = footer(i+1, byBytes, shortened+cellsShortened, rowHit, cellLimit, d, refine)
		case more:
			f = footer(i+1, moreThan, shortened+cellsShortened, rowHit, cellLimit, d, refine)
		default:
			f = footer(i+1, "", shortened+cellsShortened, rowHit, cellLimit, d, refine)
		}
		if b.Len()+line.Len()+len(f) > maxBytes {
			break
		}
		b.WriteString(line.String())
		shortened += cellsShortened
		hit = rowHit
		written++
	}

	switch {
	case written < len(rows):
		b.WriteString(footer(written, byBytes, shortened, hit, cellLimit, d, refine))
	case more:
		b.WriteString(footer(written, moreThan, shortened, hit, cellLimit, d, refine))
	default:
		b.WriteString(footer(written, "", shortened, hit, cellLimit, d, refine))
	}
	return b.String(), nil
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
