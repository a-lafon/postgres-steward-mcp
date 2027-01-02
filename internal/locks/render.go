package locks

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/a-lafon/postgres-steward-mcp/internal/config"
	"github.com/a-lafon/postgres-steward-mcp/internal/format"
)

// emptyLine is the whole lock part when nothing is waiting: like analyze_db_health, the tool reports problems only.
const emptyLine = "-- no lock wait in progress\n"

// sessionReserve is the room the lock part leaves to the open transactions: their notes, header and footer.
const sessionReserve = 400

// renderSnapshot writes the lock waits, then the open transactions, within --max-bytes together.
func renderSnapshot(s snapshot, cfg *config.Config) (string, error) {
	locks, err := renderLocks(s, cfg, cfg.MaxBytes-sessionReserve)
	if err != nil {
		// shortcut: near the 1024-byte minimum, a lock storm's chain note leaves no room for the open
		// transactions, so they are left out; upgrade by naming fewer chains when the budget is that small.
		return renderLocks(s, cfg, cfg.MaxBytes)
	}
	sessions, err := renderSessions(s, cfg, cfg.MaxBytes-len(locks))
	if err != nil {
		return "", err
	}
	return locks + sessions, nil
}

func renderSessions(s snapshot, cfg *config.Config, maxBytes int) (string, error) {
	t := format.Table{
		Columns:   []string{"pid", "user", "application", "state", "tx_start", "tx_age", "query_age", "wait_event", "query"},
		Limit:     cfg.MaxRows,
		Prefix:    "-- open transactions, oldest first",
		ByteLimit: cfg.MaxBytes,
	}
	hidden, role := 0, ""
	for _, x := range s.sessions {
		if x.Hidden {
			hidden, role = hidden+1, x.Role
			continue
		}
		t.Rows = append(t.Rows, []format.Cell{pidCell(x.PID), cell(x.User), cell(x.Application), cell(x.State),
			cell(x.TxStart), cell(x.TxAge), cell(x.QueryAge), cell(x.Wait), cell(x.Query)})
	}
	if hidden > 0 {
		t.Prefix += "\n-- " + format.Count(hidden, "session", "sessions") + " of other roles not listed: grant pg_read_all_stats to " +
			format.Field(role) + " to read their transactions"
	}
	return format.Render(t, maxBytes, cfg.MaxCell, s.elapsed)
}

func renderLocks(s snapshot, cfg *config.Config, maxBytes int) (string, error) {
	if len(s.rows) == 0 {
		return s.replica + emptyLine, nil
	}
	t := format.Table{
		Columns:   []string{"blocked_pid", "waiting", "lock", "blocking_pid", "root_pid", "blocking_state", "tx_age", "blocking_query"},
		Limit:     cfg.MaxRows,
		Prefix:    s.replica + chainNote(s.chains),
		ByteLimit: cfg.MaxBytes,
	}
	for _, r := range s.rows {
		t.Rows = append(t.Rows, []format.Cell{pidCell(r.Blocked), cell(r.Waiting), cell(&r.Lock), pidCell(r.Blocking), pidCell(r.Root),
			cell(r.State), cell(r.TxAge), cell(r.Query)})
	}
	// The role alone does not mean anything is masked: a role reading only its own sessions sees them whole.
	// The note is a reading of the report, so it goes out only when the report really has a hidden cell.
	if !s.rows[0].HasStats && slices.ContainsFunc(s.rows, row.hidden) {
		t.Prefix += "\n-- session details hidden: grant pg_read_all_stats to " + format.Field(s.rows[0].Role) +
			" to read waits, states and query texts"
	}
	return format.Render(t, maxBytes, cfg.MaxCell, s.elapsed)
}

func (r row) hidden() bool {
	return r.Waiting == nil || r.Blocking != 0 && (r.State == nil || r.TxAge == nil || r.Query == nil)
}

// namedChains caps how many chains the note names. format.Render refuses the whole result when the prefix
// overflows --max-bytes rather than truncating it, so an uncapped note reports nothing at all precisely
// during a lock storm: 15 chains already overflow the documented 1024-byte minimum. A named chain costs at
// most about 90 bytes, so five of them leave over half of that minimum budget to the rows.
const namedChains = 5

// chainNote names each chain by its root, its state and the age of its transaction, longest-held first.
// A root whose details are hidden keeps its pid and its count of waiting sessions. pg_blocking_pids returns 0 for a
// prepared transaction, which has no session to end.
func chainNote(chains []chain) string {
	var parts []string
	for _, c := range chains[:min(len(chains), namedChains)] {
		p := fmt.Sprintf("root pid %d", c.Blocking)
		if c.State != nil && c.TxAge != nil {
			p += ", " + format.Field(*c.State) + " for " + format.Field(*c.TxAge)
		}
		if c.Blocking == 0 {
			p += " (a prepared transaction of pg_prepared_xacts, ended by COMMIT PREPARED or ROLLBACK PREPARED)"
		}
		parts = append(parts, p+", "+format.Count(c.waiting, "session", "sessions")+" waiting")
	}
	note := "-- " + format.Count(len(chains), "chain", "chains") + ", " + strings.Join(parts, "; ")
	if rest := len(chains) - len(parts); rest > 0 {
		note += fmt.Sprintf("; +%d more", rest)
	}
	return note
}

func pidCell(pid int32) format.Cell { return strconv.AppendInt(nil, int64(pid), 10) }

// cell leaves a hidden detail NULL rather than inventing one.
func cell(s *string) format.Cell {
	if s == nil {
		return nil
	}
	return format.Cell(*s)
}
