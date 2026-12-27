package format

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// FuzzRender checks what Render promises: the whole text, prefix and footer included, stays within maxBytes, and no
// cell breaks its line. Every cell is a value the server sent, so none of it was written here. Rows are padded to the
// column count because a caller never builds a ragged table.
func FuzzRender(f *testing.F) {
	f.Add("a,b\nc,d", "-- top queries", false, 200, 40, 0)
	f.Add(strings.Repeat("é", 300), "", true, 64, 8, 4096)
	f.Add("\xff\xfe,\n,\"", "x", true, 0, 0, 1)
	f.Add("\r,\t\\\r", "", false, 200, 40, 0)
	f.Add(strings.Repeat(strings.Repeat("é", 30)+"\n", 10), "", true, 300, 40, 0) // the budget counts bytes
	f.Fuzz(func(t *testing.T, body, prefix string, more bool, maxBytes, maxCell, cellLimit int) {
		if maxBytes < 0 || maxBytes > 1<<16 || maxCell < 0 || maxCell > 1<<10 || cellLimit < 0 || cellLimit > 1<<12 {
			t.Skip()
		}
		var rows [][]Cell
		for _, line := range strings.Split(body, "\n") {
			row := make([]Cell, 2)
			for j, field := range strings.SplitN(line, ",", 2) {
				row[j] = Cell(field)
			}
			rows = append(rows, row)
		}
		out, err := Render(Table{Columns: []string{"a", "b"}, Rows: rows, More: more, Prefix: prefix, CellLimit: cellLimit}, maxBytes, maxCell, time.Second)
		text := strings.TrimPrefix(out, prefix) // its header, its rows and at most 3 footer lines
		if err == nil && (len(out) > maxBytes || strings.ContainsAny(text, "\r\t") || strings.Count(text, "\n") > len(rows)+5) {
			t.Fatalf("%d bytes for a %d-byte budget and %d rows:\n%s", len(out), maxBytes, len(rows), out)
		}
	})
}

// FuzzCut checks Cut and Shorten against a plain walk over the code points, also of a value that is not valid UTF-8 or
// that ends inside a rune.
func FuzzCut(f *testing.F) {
	// One seed per encoding width: the bytes of the first max code points are what Cut has to find.
	f.Add("hello", 3)
	f.Add(strings.Repeat("é", 100), 10)
	f.Add(strings.Repeat("é", 30), 10)           // the longest text left whole
	f.Add("\xff\xfe"+strings.Repeat("a", 50), 1) // not UTF-8 at all
	f.Add(strings.Repeat("\U0001F600", 40), 10)
	f.Add(strings.Repeat("\U0001F600", 40), 0)
	f.Fuzz(func(t *testing.T, s string, max int) {
		if max < 0 || max > 1<<16 {
			t.Skip()
		}
		want, n, end := s, 0, 0
		for i := range s {
			if n == max {
				end = i
			}
			n++
		}
		if n > max+20 {
			want = fmt.Sprintf("%s…[+%d chars]", s[:end], n-max)
		}
		got, cut := Cut([]byte(s), max)
		if string(got) != want || cut != (want != s) || Shorten(s, max) != want {
			t.Fatalf("Cut(%q, %d) = %q, %v; want %q", s, max, got, cut, want)
		}
	})
}

// FuzzSummarizeTSVector walks the escape rules of a tsvector over byte offsets on text the server sent: a
// malformed value must be refused, never read past its end.
func FuzzSummarizeTSVector(f *testing.F) {
	f.Add("'cat':1 'sat':2,3")
	f.Add(`'it''s' 'a\'b'`)
	f.Add("'")
	f.Add(`'a\`)
	f.Fuzz(func(t *testing.T, s string) {
		if got, ok := SummarizeTSVector(s); ok != strings.HasPrefix(got, "[tsvector: ") || !ok && got != "" {
			t.Fatalf("SummarizeTSVector(%q) = %q, %v", s, got, ok)
		}
	})
}
