// Package format renders tool results as compact, bounded text: CSV tables with a footer line, unit helpers
// and error text. Every tool renderer uses only this package to write its output.
package format

import (
	"fmt"
	"math"
	"strconv"
	"time"
	"unicode/utf8"
)

// scale writes v, a number of units, with one decimal below 10 and as an integer above. It moves to the first of the
// larger units, each base times the one before, when v or its rounding reaches base.
func scale(v, base float64, unit string, larger ...string) string {
	r := math.Round(v)
	if v < 10 {
		r = math.Round(v*10) / 10
	}
	switch {
	case r >= base && len(larger) > 0:
		return scale(v/base, base, larger[0], larger[1:]...)
	case r < 10:
		return fmt.Sprintf("%.1f%s", r, unit)
	}
	return fmt.Sprintf("%.0f%s", r, unit)
}

// Size formats a byte count, 1024-based, in the style of pg_size_pretty: 512 bytes, 2.3 kB, 120 MB, 1.4 GB.
func Size(bytes int64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%d bytes", bytes)
	}
	return scale(float64(bytes)/1024, 1024, " kB", " MB", " GB", " TB")
}

// Approx formats a count: exact below 1 000, then 1.2k, 16k, 210M, 1.9B.
func Approx(n int64) string {
	switch {
	case n <= -1000:
		return "-" + scale(float64(n)/-1000, 1000, "k", "M", "B")
	case n < 1000:
		return strconv.FormatInt(n, 10)
	}
	return scale(float64(n)/1000, 1000, "k", "M", "B")
}

// Duration formats a duration: 0.4 ms below 1 ms, 38 ms up to 1 s, then 6.1 s.
func Duration(d time.Duration) string {
	ms := float64(d) / float64(time.Millisecond)
	switch {
	case ms < 1:
		return fmt.Sprintf("%.1f ms", ms)
	case math.Round(ms) < 1000:
		return fmt.Sprintf("%.0f ms", ms)
	default:
		return fmt.Sprintf("%.1f s", d.Seconds())
	}
}

// Percent formats a ratio given as a 0-1 fraction: 0.992 gives 99.2%.
func Percent(frac float64) string {
	return fmt.Sprintf("%.1f%%", frac*100)
}

// PercentChange formats a change given as a fraction, always signed: -0.998 gives -99.8%, 0.065 gives +6.5%.
func PercentChange(frac float64) string {
	p := math.Round(frac*1000) / 10
	if p == 0 {
		return "+0.0%"
	}
	return fmt.Sprintf("%+.1f%%", p)
}

// minCut is the least number of code points a cut must remove: the "…[+N chars]" marker is about as long as a
// small cut, so a value at most max+minCut long is left whole.
const minCut = 20

// Shorten cuts s to its first max code points followed by "…[+N chars]", N being the number of code points removed.
// A value that would lose 20 code points or fewer is returned unchanged.
func Shorten(s string, max int) string {
	c, _ := Cut([]byte(s), max)
	return string(c)
}

// Cut is Shorten on a cell read from the server: it copies only the code points it keeps, so a reader can hold
// a bounded result without ever holding the whole value. Render leaves the text it returns alone when it renders with
// the same max.
func Cut(c []byte, max int) (Cell, bool) {
	n := utf8.RuneCount(c)
	if n <= max+minCut {
		return append(Cell{}, c...), false
	}
	kept := 0
	for range max {
		_, size := utf8.DecodeRune(c[kept:])
		kept += size
	}
	return fmt.Appendf(nil, "%s…[+%d chars]", c[:kept], n-max), true
}
