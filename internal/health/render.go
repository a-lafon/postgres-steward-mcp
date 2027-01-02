package health

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/a-lafon/postgres-steward-mcp/internal/format"
)

const (
	nameWidth  = 13
	maxPerKind = 10 // the findings of a kind that the report names
)

// section is the report part of one check: its problems, or OK with optional facts.
type section struct {
	name  string
	facts string
	lines []string
}

// add adds a problem.
func (s *section) add(text string, values ...any) {
	s.lines = append(s.lines, "! "+format.OneLine(fmt.Sprintf(text, values...)))
}

// addAll adds a problem per finding, up to maxPerKind, then the number of the others, which kind names.
func addAll[T any](s *section, kind string, found []T, text func(T) string) {
	for i, f := range found {
		if i == maxPerKind {
			s.add("… and %d more %s", len(found)-maxPerKind, kind)
			return
		}
		s.add("%s", text(f))
	}
}

// text writes the name of the section before its first line and aligns the others with it.
func (s section) text() string {
	lines := s.lines
	if len(lines) == 0 {
		lines = []string{"OK"}
		if s.facts != "" {
			lines = []string{"OK (" + s.facts + ")"}
		}
	}
	return fmt.Sprintf("%-*s", nameWidth, s.name) + strings.Join(lines, "\n"+strings.Repeat(" ", nameWidth))
}

// renderReport joins the sections, and cuts the report between two of them when it would exceed maxBytes.
func renderReport(sections []section, maxBytes int) string {
	texts := make([]string, len(sections))
	for i, s := range sections {
		texts[i] = s.text()
	}
	return format.Fit(texts, maxBytes, 1) + "\n"
}

func (r indexResult) render(s *section) {
	addAll(s, "invalid", r.Invalid, func(ix indexInfo) string {
		return fmt.Sprintf("invalid: %s.%s on %s.%s", ix.Schema, ix.Name, ix.Schema, ix.Table)
	})
	addAll(s, "duplicate", byPartition(r.Duplicates, dupPair.pattern), func(same []dupPair) string {
		ix, cov := same[0].Index, same[0].Covering
		if len(same) > 1 {
			root, pattern := same[0].pattern()
			return fmt.Sprintf("duplicate on %d partitions of %s: %s; e.g. %s", len(same), root, pattern, ix.Table)
		}
		return fmt.Sprintf("duplicate: %s.%s%s covered by %s.%s%s", ix.Schema, ix.Name, ix.columns(), cov.Schema, cov.Name, cov.columns())
	})
	addAll(s, "bloated", r.Bloated, func(b bloatedIndex) string {
		return fmt.Sprintf("bloated: %s.%s on %s.%s, ~%s wasted of %s", b.Schema, b.Name, b.Schema, b.Table, format.Size(b.Wasted), format.Size(b.Size))
	})
	if r.BloatErr != nil {
		msg, _ := errText(r.BloatErr)
		s.add("bloat check failed: %s", msg)
	}
	limit := format.Size(bloatMinBytes)
	notEstimated := func(n int64, why string) {
		if n > 0 {
			s.add("bloat not estimated for %s of %s or more: %s", plural(n, "index", "indexes"), limit, why)
		}
	}
	notEstimated(r.Unreadable, "statistics not readable by "+format.Field(r.Role)+" (estimating bloat needs SELECT on the indexed columns)")
	notEstimated(r.Unanalysed, "no statistics on their columns, run ANALYZE on their tables")
	notEstimated(r.Expression, "an expression in their keys, whose width the estimate cannot read")
	if len(r.Unused) > 0 {
		s.add("%s", unusedText(r.Unused))
	}
	s.facts = fmt.Sprintf("bloat: no btree index of %s or more to check", limit)
	if r.Large > 0 {
		// The threshold is also the least waste reported: a large index can be half empty and stay below it.
		s.facts = fmt.Sprintf("bloat checked on %s of %s or more, none wastes %s", plural(r.Large, "btree index", "btree indexes"), limit, limit)
	}
}

// unusedText names the first of the rarely used indexes.
func unusedText(unused []unusedIndex) string {
	var names []string
	var total int64
	for _, same := range byPartition(unused, unusedIndex.pattern) {
		name := same[0].Schema + "." + same[0].Name
		if len(same) > 1 {
			root, pattern := same[0].pattern()
			name = fmt.Sprintf("%s (%d partitions of %s)", pattern, len(same), root)
		}
		var size, scans int64
		for _, u := range same {
			size += u.Size
			scans += u.Scans
		}
		total += size
		names = append(names, fmt.Sprintf("%s %s %s", name, format.Size(size), format.Count(int(scans), "scan", "scans")))
	}
	if len(names) > maxPerKind {
		names = append(names[:maxPerKind], "…")
	}
	return fmt.Sprintf("rarely used (<= %d scans, over up to %s since %s): %d indexes, %s: %s", unusedMaxScans,
		format.Count(unused[0].Days, "day", "days"), timestamp(unused[0].Since), len(unused), format.Size(total), strings.Join(names, ", "))
}

// byPartition groups the findings that the partitions of a tree repeat, at the place of the first one. pattern returns
// the root of the tree, "" for a finding outside one, and a text that is the same for each partition.
func byPartition[T any](found []T, pattern func(T) (root, text string)) [][]T {
	type key struct{ root, text string }
	var groups [][]T
	place := map[key]int{}
	for _, f := range found {
		root, text := pattern(f)
		i, ok := place[key{root, text}]
		if !ok || root == "" {
			i = len(groups)
			place[key{root, text}] = i
			groups = append(groups, nil)
		}
		groups[i] = append(groups[i], f)
	}
	return groups
}

func (d dupPair) pattern() (root, text string) {
	return d.Index.Root, template(d.Index.Name, d.Index.Table) + d.Index.columns() + " covered by " +
		template(d.Covering.Name, d.Covering.Table) + d.Covering.columns()
}

// columns is what the index holds, after a space.
func (ix indexInfo) columns() string {
	text := " (" + strings.Join(ix.Columns, ", ") + ")"
	if len(ix.Included) > 0 {
		text += " INCLUDE (" + strings.Join(ix.Included, ", ") + ")"
	}
	return text
}

func (u unusedIndex) pattern() (root, text string) {
	return u.Root, u.Schema + "." + template(u.Name, u.Table)
}

// template replaces the name of the partition in the name of its index. A name that does not hold it is left unchanged.
func template(name, table string) string { return strings.ReplaceAll(name, table, "<partition>") }

func (r connectionResult) render(s *section) {
	total, idle := format.Approx(r.Total), format.Approx(r.IdleInTx)
	if float64(r.Total) > maxConnectionsUsed*float64(r.Limit) {
		s.add("%s of %s client connections used (threshold %.0f%%; the limit is max_connections minus the reserved ones)",
			total, format.Approx(r.Limit), maxConnectionsUsed*100)
	}
	if r.IdleInTx > maxIdleInTx {
		s.add("%s idle in transaction (threshold %s)", idle, format.Approx(maxIdleInTx))
	}
	if r.Hidden > 0 {
		s.add("%s of %s sessions hidden, idle in transaction not counted for them: grant pg_read_all_stats to %s to read their state",
			format.Approx(r.Hidden), total, format.Field(r.Role))
	}
	s.facts = fmt.Sprintf("cluster: %s of %s client connections used, %s idle in transaction", total, format.Approx(r.Limit), idle)
}

func (r vacuumResult) render(s *section) {
	addAll(s, "wraparound", r.Wraparound, func(w wraparoundTable) string {
		return fmt.Sprintf("wraparound: %s.%s has %s transactions left (threshold %s)", w.Schema, w.Table, format.Approx(w.Left), format.Approx(xidThreshold))
	})
	addAll(s, "dead rows", r.Dead, func(d deadRowsTable) string {
		// A statistics reset clears the vacuum times: without one, only the window can be told, not "never".
		last := "no vacuum recorded since " + timestamp(d.Since)
		if d.LastVacuum != nil {
			last = "last vacuum " + timestamp(*d.LastVacuum)
		}
		return fmt.Sprintf("dead rows: %s.%s %s (%s dead, %s live), %s", d.Schema, d.Table,
			format.Percent(float64(d.Dead)/float64(d.Dead+d.Live)), format.Approx(d.Dead), format.Approx(d.Live), last)
	})
}

func (r sequenceResult) render(s *section) {
	addAll(s, "sequence", r.Over, func(q sequenceUse) string {
		what := q.DataType
		if q.OwnerCol != "" {
			what = fmt.Sprintf("%s.%s.%s, %s", q.OwnerSchema, q.OwnerTable, q.OwnerCol, q.DataType)
		}
		return fmt.Sprintf("%s.%s (%s): %s used, %s left", q.Schema, q.Name, what, format.Percent(q.Used), format.Approx(int64(max(q.Left, 0))))
	})
	if r.Unreadable > 0 {
		s.add("%s not checked: grant SELECT on the unreadable sequences to %s", plural(r.Unreadable, "sequence", "sequences"), format.Field(r.Role))
	}
	if r.Readable == 0 {
		s.facts = "no sequences"
	}
}

func (r replicationResult) render(s *section) {
	// As in fail: a receiver read the server does not implement (0A000) is a fact, any other failure a problem.
	var receiverMsg, receiverCode string
	if r.ReceiverErr != nil {
		receiverMsg, receiverCode = errText(r.ReceiverErr)
		receiverMsg = cmp.Or(receiverMsg, receiverCode)
	}
	var lag time.Duration
	if r.Lag != nil {
		lag = time.Duration(*r.Lag * float64(time.Second))
	}
	limit := maxLag + time.Duration(r.Delay*float64(time.Second))
	switch {
	case !r.Replica:
		s.facts = fmt.Sprintf("primary, %d replicas, %d slots", r.Replicas, r.Slots)
		if lag > maxLag {
			s.add("a replica is %s behind (threshold %s), which is normal only if it sets recovery_min_apply_delay", format.Duration(lag), format.Duration(maxLag))
		}
	case r.ReceiverErr == nil && !r.Streaming:
		s.add("replica is not streaming from its primary")
	default:
		s.facts = "replica"
		if r.ReceiverErr == nil {
			s.facts += ", streaming"
		}
		switch {
		case r.Lag == nil:
			s.facts += ", lag unknown"
		case lag == 0:
			s.facts += ", lag 0"
		default:
			s.facts += ", lag " + format.Duration(lag)
		}
		if lag > limit {
			s.add("replica is %s behind its primary (threshold %s)", format.Duration(lag), format.Duration(limit))
		}
		if receiverCode == "0A000" {
			s.facts += ", receiver state not available: " + receiverMsg
		}
	}
	if r.Paused {
		s.add("replay is paused on this replica, which shows older and older data: SELECT pg_wal_replay_resume() resumes it")
	}
	addAll(s, "inactive slot", r.Inactive, func(sl inactiveSlot) string {
		text := fmt.Sprintf("inactive slot %s (%s)", sl.Name, sl.Type)
		if sl.Type == "logical" {
			text += ", database " + string(sl.Database)
		}
		return text
	})
	if r.ReceiverErr != nil && receiverCode != "0A000" {
		s.add("receiver check failed: %s", receiverMsg)
	}
}

func (r bufferResult) render(s *section) {
	limit := strconv.FormatFloat(cacheHitThreshold*100, 'f', -1, 64) + "%"
	var rates []string
	cache := func(name, content string, rate *float64, culprits string) {
		if rate == nil {
			return
		}
		shown := format.Percent(*rate)
		// The rate is compared as shown, so that 94.96% reads 95.0% and is not reported below 95%.
		if n, _ := strconv.ParseFloat(strings.TrimSuffix(shown, "%"), 64); n < cacheHitThreshold*100 {
			s.add("%s cache hit %s (below %s)%s", name, shown, limit, culprits)
		}
		rates = append(rates, shown+" "+content)
	}
	cache("table", "tables", r.Tables, r.culpritText())
	cache("index", "indexes", r.Indexes, "")
	s.facts = "no cache statistics yet"
	if len(rates) > 0 {
		s.facts = "cache hit " + strings.Join(rates, ", ")
	}
}

// culpritText is ": <table> <pct> of disk reads, <n> seq scans; ..." or "" when no table is named.
func (r bufferResult) culpritText() string {
	if len(r.Culprits) == 0 {
		return ""
	}
	parts := make([]string, len(r.Culprits))
	for i, c := range r.Culprits {
		parts[i] = fmt.Sprintf("%s %d%% of disk reads, %s", c.Table, int(c.Share*100+1e-9), plural(c.SeqScans, "seq scan", "seq scans"))
	}
	return ": " + strings.Join(parts, "; ")
}

func (r constraintResult) render(s *section) {
	addAll(s, "constraint", r, func(c invalidConstraint) string {
		text := fmt.Sprintf("%s.%s.%s", c.Schema, c.Table, c.Name)
		if c.RefTable != "" {
			text += fmt.Sprintf(" referencing %s.%s", c.RefSchema, c.RefTable)
		}
		return text + " is NOT VALID"
	})
}

// plural is format.Count for a number that may be large: 7.8k scans.
func plural(n int64, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return format.Approx(n) + " " + many
}

func timestamp(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }
