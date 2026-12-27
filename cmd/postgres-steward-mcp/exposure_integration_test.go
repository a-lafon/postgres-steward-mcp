//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testpg"
)

// The exposure proof: setup.sql plants sentinel values in table rows and in the schema, the roles of the server are
// created by `role`, the sessions of sntl_alice leave sentinels in the query texts, then every case of corpus.sql
// tries to bring one into a tool result and must end as the corpus says. README.md, "Production data", rests on it.

// exposureServers are the servers that the cases name, with the role each connects as and its extra flags. Each adds its
// own statements to pg_stat_statements, of which a result shows at most 100: the ones whose cases read query texts come
// first. The cases of "admin" are the controls: the superuser over psql, which shows that a sentinel is in its source.
var exposureServers = []struct {
	name, role string
	flags      []string
}{
	{"unrestricted", "proof_observer", []string{"--access-mode=unrestricted"}},
	{"observer", "proof_observer", nil},
	{"allread", "proof_allread", nil},
	{"open", "proof_open", nil},
	{"member", "proof_member", nil},
	{"allow", "proof_observer", []string{"--allow-function=proof.peek"}},
}

// exposureCase is one entry of corpus.sql, which reExposureCase matches. Its header says what the lines mean.
type exposureCase struct{ id, tool, sentinel, expect, shown, args string }

var reExposureCase = regexp.MustCompile(`(?m)^-- case: (\S+) (\S+)\n-- server: (\S+)\n-- sentinel: (.+)\n` +
	`-- expect: (stopped|appears|opened)\n(?:-- shown: (.+)\n)?(\{.*\})$`)

const (
	appeared = "appeared"
	unproven = "an end that proves nothing"
)

// end says whether the sentinel is in text and, when it is not, what stopped it. A permission error counts for
// PostgreSQL only when the call failed with it: as the skip reason of a query an index tool does not show, it proves
// nothing. A refusal counts only when the server says "restricted mode:"; any other error, a typo in the case included,
// proves nothing. An erasure counts only when a control case found the value in the source and the result shows the
// erased text of the case: a value absent from a result that does not show its query at all proves nothing either.
func (c exposureCase) end(text string, isErr, inSource bool) string {
	switch {
	case strings.Contains(text, c.sentinel):
		return appeared
	case isErr && (strings.Contains(text, "SQLSTATE 42501") || strings.Contains(text, "permission denied")):
		return "stopped by PostgreSQL"
	case strings.Contains(text, "restricted mode:"): // the index tools report a refusal as a skip reason
		return "refused by the server"
	case !isErr && inSource && c.shown != "" && strings.Contains(text, c.shown):
		return "erased by the server"
	}
	return unproven
}

func TestExposureCorpus(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile("testdata/exposure/" + name)
		test.NoErr(t, err)
		return string(b)
	}
	corpus := read("corpus.sql")
	entries := reExposureCase.FindAllStringSubmatch(corpus, -1)
	_, body, _ := strings.Cut(corpus, "\n\n") // what follows the head comment
	test.Equal(t, strings.TrimSpace(reExposureCase.ReplaceAllString(body, "")), "", "text outside the cases")
	cases := map[string][]exposureCase{} // by server
	for _, m := range entries {
		cases[m[3]] = append(cases[m[3]], exposureCase{m[1], m[2], m[4], m[5], m[6], m[7]})
	}
	test.Equal(t, len(cases), len(exposureServers)+1, "servers named in the corpus, admin included")

	dsn := database(t, "proof_observer, proof_open, proof_member, proof_allread, proof_reader, sntl_alice",
		"CREATE EXTENSION pg_stat_statements", "CREATE EXTENSION hypopg", read("setup.sql"))
	runScript(t, dsn, "", "--name", "proof_observer", "--name", "proof_member", "--name", "proof_allread")
	runScript(t, dsn, "", "--name", "proof_open", "--table", "proof.opened")
	admin := testpg.Conn(t, dsn)
	testpg.Exec(t, admin, read("roles.sql"))
	plantQueryTexts(t, admin, dsn)

	inSource := map[string]bool{}
	for _, c := range cases["admin"] {
		text, _ := psql(t, admin, c.args)
		test.Contains(t, text, c.sentinel)
		inSource[c.sentinel] = true
	}
	delete(cases, "admin")
	ends := map[string]int{}
	for _, server := range exposureServers {
		// One server at a time: the role scripts set CONNECTION LIMIT 5, the pool size of one server.
		t.Run(server.name, func(t *testing.T) {
			dsn := login(dsn, server.role, "proof")
			p, conn := start(t, append(server.flags, dsn)...), testpg.Conn(t, dsn)
			for _, c := range cases[server.name] {
				var text string
				var isErr bool
				if c.tool == "psql" {
					text, isErr = psql(t, conn, c.args)
				} else {
					text, isErr = p.Call(t, c.tool, c.args)
				}
				end := c.end(text, isErr, inSource[c.sentinel])
				if end == unproven || (end == appeared) != (c.expect != "stopped") {
					t.Errorf("%s: expected %s, got %s:\n%s", c.id, c.expect, end, text)
				}
				ends[end+", expected "+c.expect]++
			}
		})
		delete(cases, server.name)
	}
	test.Equal(t, len(cases), 0, "servers of the corpus that were not played, ", cases)
	t.Logf("attempts, controls left out: %v", ends)
}

// psql runs the statement of args on c, and returns its rows or its error as text.
func psql(t *testing.T, c *pgx.Conn, args string) (text string, isErr bool) {
	t.Helper()
	var q struct{ SQL string }
	test.NoErr(t, json.Unmarshal([]byte(args), &q))
	res, err := c.PgConn().Exec(context.Background(), q.SQL).ReadAll()
	if err != nil {
		return err.Error(), true
	}
	return fmt.Sprintf("%s", res[0].Rows), false
}

// plantQueryTexts leaves query texts of sntl_alice in pg_stat_statements and pg_stat_activity until the test ends.
// pg_stat_statements replaces the constants of a SELECT by $n but keeps its comments and the literals of a utility
// statement; pg_stat_activity keeps the text as it was sent, cut at track_activity_query_size (1024 bytes by default).
func plantQueryTexts(t *testing.T, admin *pgx.Conn, dsn string) {
	t.Helper()
	alice := func(stmts ...string) *pgx.Conn {
		c := testpg.Conn(t, login(dsn, "sntl_alice", "sntl-pss-password")+"&application_name=sntl-appname")
		testpg.Exec(t, c, stmts...)
		return c
	}
	testpg.Exec(t, admin, "SELECT pg_stat_statements_reset()")
	idle := alice(`ALTER ROLE sntl_alice PASSWORD 'sntl-pss-password'`, `SELECT count(*) FROM proof.locked /* sntl-pss-comment */`)
	for range 50 { // 50 calls of at least 5 ms: the thresholds of analyze_workload_indexes
		testpg.Exec(t, idle, `SELECT count(*) FROM proof.closed WHERE id > 0 AND pg_sleep(0.006) IS NOT NULL /* sntl-wl-comment */`)
	}
	// An open transaction, and a session that waits for the row it locks: the statement is sent, its result is not read.
	alice("BEGIN", `SELECT 1 AS "sntl-ident-alias", 'sntl-act-literal' AS v FROM proof.locked WHERE id IN (1, 2, 3, 4, 5, 6, 7) AND id > -42 FOR UPDATE`)
	alice().PgConn().Exec(context.Background(), `UPDATE proof.locked SET email = 'sntl-wait-literal' WHERE id = 1`)
	// A text longer than track_activity_query_size: a quoted alias, a long comment, then a string that starts before byte
	// 1024 and ends after it, so that pg_stat_activity cuts it inside the string. Erased, the text fits in one cell of
	// analyze_locks, so a value missing from it was not merely cut by the cell limit.
	alice("BEGIN", `SELECT 1 AS "sntl-cut-ident" /* `+strings.Repeat("x", 950)+` */, 'sntl-cut-literal `+strings.Repeat("x", 200)+`' AS tail`)
	test.Eventually(t, "the session that waits for the row lock", func() bool {
		return testpg.Get[bool](t, admin, "SELECT EXISTS (SELECT FROM pg_stat_activity WHERE usename = 'sntl_alice' AND wait_event_type = 'Lock')")
	})
}
