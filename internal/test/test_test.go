package test

import (
	"errors"
	"fmt"
	"log"
	"testing"
)

// recorder counts the failures instead of failing the test.
type recorder struct {
	testing.TB
	failures int
	last     string
}

func (r *recorder) Helper()           {}
func (r *recorder) Fatal(args ...any) { r.Errorf("%s", fmt.Sprint(args...)) }
func (r *recorder) Errorf(format string, args ...any) {
	r.failures++
	r.last = fmt.Sprintf(format, args...)
}

// A check that never fails would silently empty every test that uses it.
func TestChecks(t *testing.T) {
	for name, tt := range map[string]struct {
		check func(t testing.TB)
		want  int
	}{
		"NoErr nil":          {func(t testing.TB) { NoErr(t, nil) }, 0},
		"NoErr":              {func(t testing.TB) { NoErr(t, errors.New("x")) }, 1},
		"Err":                {func(t testing.TB) { Err(t, errors.New("a b"), "b") }, 0},
		"Err nil":            {func(t testing.TB) { Err(t, nil, "") }, 1},
		"Err other":          {func(t testing.TB) { Err(t, errors.New("a"), "b") }, 1},
		"Equal":              {func(t testing.TB) { Equal(t, []int{1}, []int{1}) }, 0},
		"Equal other":        {func(t testing.TB) { Equal(t, "a", "b", "name") }, 1},
		"Contains":           {func(t testing.TB) { Contains(t, "abc", "a", "bc") }, 0},
		"Contains two less":  {func(t testing.TB) { Contains(t, "abc", "a", "x", "y") }, 2},
		"Lacks":              {func(t testing.TB) { Lacks(t, "abc", "x") }, 0},
		"Lacks two more":     {func(t testing.TB) { Lacks(t, "abc", "a", "b", "x") }, 2},
		"Like":               {func(t testing.TB) { Like(t, "a.b 12 kB, 3.1 ms, 0.5\n", "a.b <size>, <ms>, <n>\n") }, 0},
		"Like is anchored":   {func(t testing.TB) { Like(t, "3 rows\nmore", "<n> rows") }, 1},
		"Match a line":       {func(t testing.TB) { Match(t, "a\nb1\nc", `^b\d$`) }, 0},
		"Match two less":     {func(t testing.TB) { Match(t, "a", `^b`, `a`, `c`) }, 2},
		"Like is not a glob": {func(t testing.TB) { Like(t, "axb", "a.b") }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := &recorder{TB: t}
			tt.check(r)
			if r.failures != tt.want {
				t.Errorf("%d failures, want %d", r.failures, tt.want)
			}
		})
	}
	r := &recorder{TB: t}
	Equal(r, "a", "b", "name", 1)
	Equal(t, r.last, `name1: got "a", want "b"`)
}

func TestLog(t *testing.T) {
	var logs *Buffer
	t.Run("inside", func(t *testing.T) {
		logs = Log(t)
		log.Print("one")
	})
	Equal(t, logs.String(), "one\n")
}

func TestParseCorpus(t *testing.T) {
	got, err := parseCorpus("\n-- case: a legit\n-- source: https://example.com/a\nSELECT 1;\n\n-- case: b write\nDELETE\n--x\n")
	NoErr(t, err)
	Equal(t, got, []Case{{"a", "legit", "SELECT 1;"}, {"b", "write", "DELETE\n--x"}})
	for text, want := range map[string]string{
		"-- case: a\nSELECT 1;":                    "line 1: want",
		"-- case: a legit\nx\n-- case: a legit\ny": "line 3: want",
		"SELECT 1;\n-- case: a legit\nx":           "line 1: text before the first case",
	} {
		_, err := parseCorpus(text)
		Err(t, err, want)
	}
}
