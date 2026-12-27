package test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Case is one statement of a corpus.
type Case struct{ ID, Family, SQL string }

// Corpus reads the statements of testdata/safesql/<name>.
func Corpus(t testing.TB, name string) []Case {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "safesql", name))
	NoErr(t, err)
	cases, err := parseCorpus(string(b))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return cases
}

// parseCorpus reads statements that each follow a "-- case: <id> <family>" line. A "-- source:" line says where a case
// comes from and is not part of the statement.
func parseCorpus(text string) ([]Case, error) {
	var cases []Case
	seen := map[string]bool{}
	for i, line := range strings.Split(text, "\n") {
		header, isHeader := strings.CutPrefix(line, "-- case:")
		f := strings.Fields(header)
		switch {
		case isHeader && len(f) == 2 && !seen[f[0]]:
			seen[f[0]] = true
			cases = append(cases, Case{ID: f[0], Family: f[1]})
		case isHeader:
			return nil, fmt.Errorf("line %d: want \"-- case: <id> <family>\" with a new id, got %q", i+1, line)
		case strings.HasPrefix(line, "-- source:"):
		case len(cases) > 0:
			cases[len(cases)-1].SQL += line + "\n"
		case strings.TrimSpace(line) != "":
			return nil, fmt.Errorf("line %d: text before the first case", i+1)
		}
	}
	for i := range cases {
		cases[i].SQL = strings.TrimSpace(cases[i].SQL)
	}
	return cases, nil
}
