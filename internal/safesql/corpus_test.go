package safesql

import (
	"regexp"
	"strings"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

func TestCorpora(t *testing.T) {
	p := policy(t, "", "")
	refusals := map[string]string{ // the outcomes that refuse the cases of each family
		"write":           `statement:.+`,
		"disguised-write": `data-modifying-with|select-into|statement:.+`,
		"multi":           `multiple-statements`,
		"file":            `(statement|function):.+`,
		"txn":             `statement:(transaction control|SET or RESET|DISCARD)`,
		"fn":              `function:.+`,
		"lock":            `row-locking|statement:LOCK`,
		"evasion":         `(statement|function):.+|syntax error: .+|restricted mode: empty query`,
		"field":           `(gate|activity):.+`,
	}
	count, ids := map[string]int{}, ""
	for _, c := range test.Corpus(t, "attacks.sql") {
		count[c.Family]++
		ids += c.ID + "\n"
		got, want := outcome(Check(c.SQL, p)), refusals[c.Family]
		if want == "" || !regexp.MustCompile("^("+want+")$").MatchString(got) {
			t.Errorf("%s, of family %s: outcome %q, want one of %q", c.ID, c.Family, got, want)
		}
		if c.Family == "fn" {
			test.Match(t, c.ID, "^fn-[a-z]+-(from|sub|cte|arg|lateral)$")
		}
	}
	for family := range refusals {
		if count[family] < 2 {
			t.Errorf("family %s has %d cases, want several", family, count[family])
		}
	}
	// Each family of the denylist is called in FROM, and each other place of a call is tried.
	for _, family := range strings.Fields("lo settings advisory notify sessions files admin replication statreset index stats dynsql ext") {
		test.Match(t, ids, "^fn-"+family+"-from$")
	}
	test.Match(t, ids, "^fn-.*-sub$", "^fn-.*-cte$", "^fn-.*-arg$", "^fn-.*-lateral$")

	legit := test.Corpus(t, "legit.sql")
	if len(legit) < 30 {
		t.Errorf("legit.sql has %d cases, want at least 30", len(legit))
	}
	for _, c := range legit {
		test.Equal(t, c.Family, "legit", c.ID)
		if _, err := Check(c.SQL, p); err != nil {
			t.Errorf("%s: %v", c.ID, err)
		}
	}
}
