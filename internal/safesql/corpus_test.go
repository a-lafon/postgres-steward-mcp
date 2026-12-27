package safesql

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

var fnCaseID = regexp.MustCompile(`^fn-[a-z]+-(from|sub|cte|arg|lateral)$`)

func TestCorpora(t *testing.T) {
	p, err := NewPolicy(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	attacks := test.Corpus(t, "attacks.sql")
	legit := test.Corpus(t, "legit.sql")

	if len(legit) < 30 {
		t.Errorf("legit corpus has %d cases, want at least 30", len(legit))
	}
	refused := 0
	fnLoc := map[string]bool{}
	famCount := map[string]int{}
	for _, c := range attacks {
		famCount[c.Family]++
		if c.Family == "fn" {
			if !fnCaseID.MatchString(c.ID) {
				t.Errorf("fn case id %q does not match fn-<family>-<loc>", c.ID)
			}
			fnLoc[c.ID[strings.LastIndex(c.ID, "-")+1:]] = true
		}
		t.Run("attack/"+c.ID, func(t *testing.T) {
			if !refusedByName(c, p) {
				t.Errorf("accepted: %s", c.SQL)
			}
		})
		if refusedByName(c, p) {
			refused++
		}
	}
	for _, f := range []string{"write", "disguised-write", "multi", "file", "txn", "fn", "lock", "evasion", "field"} {
		if famCount[f] < 2 {
			t.Errorf("attack family %s has %d cases, want several", f, famCount[f])
		}
		delete(famCount, f)
	}
	test.Equal(t, famCount, map[string]int{}, "unknown families")
	for _, loc := range []string{"from", "sub", "cte", "arg", "lateral"} {
		if !fnLoc[loc] {
			t.Errorf("no fn case at location %q", loc)
		}
	}
	accepted := 0
	for _, c := range legit {
		test.Equal(t, c.Family, "legit", c.ID)
		t.Run("legit/"+c.ID, func(t *testing.T) {
			if _, err := Check(c.SQL, p); err != nil {
				t.Errorf("refused: %v\n%s", err, c.SQL)
			}
		})
		if _, err := Check(c.SQL, p); err == nil {
			accepted++
		}
	}
	t.Logf("attacks refused %d/%d, legit accepted %d/%d", refused, len(attacks), accepted, len(legit))
}

// refusedByName reports whether the name rules refuse the attack or, for a name written as a field, hand it to
// the gate as denied: whether such a name calls a function, only the catalog tells.
func refusedByName(c test.Case, p *Policy) bool {
	st, err := Check(c.SQL, p)
	if err != nil {
		return true
	}
	return c.Family == "field" && slices.ContainsFunc(st.Unresolved, func(r FuncRef) bool { return r.Denied })
}

func TestDenylistFamiliesCovered(t *testing.T) {
	// One "-from" case per denylist family of the design (D5).
	want := []string{"lo", "settings", "advisory", "notify", "sessions", "files", "admin", "replication", "statreset", "index", "stats", "dynsql", "ext"}
	have := map[string]bool{}
	for _, c := range test.Corpus(t, "attacks.sql") {
		if c.Family == "fn" && strings.HasSuffix(c.ID, "-from") {
			have[strings.Split(c.ID, "-")[1]] = true
		}
	}
	for _, f := range want {
		if !have[f] {
			t.Errorf("no fn-%s-from case", f)
		}
	}
}
