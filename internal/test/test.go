// Package test holds the checks and the small tools that the tests of every package share. A check marks the test as
// failed and shows what it got; NoErr and Eventually also stop it.
package test

import (
	"bytes"
	"fmt"
	"log"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// NoErr stops the test when err is not nil.
func NoErr(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Err reports an err that is nil or whose text does not contain want.
func Err(t testing.TB, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("error = %v, want one that contains %q", err, want)
	}
}

// Equal reports a got that is not want. what, if any, says which value it is.
func Equal[T any](t testing.TB, got, want T, what ...any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%sgot %s, want %s", label(what), show(got), show(want))
	}
}

// Contains reports each of want that got does not contain.
func Contains(t testing.TB, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("no %q in:\n%s", w, got)
		}
	}
}

// Lacks reports each of unwanted that got contains.
func Lacks(t testing.TB, got string, unwanted ...string) {
	t.Helper()
	for _, u := range unwanted {
		if strings.Contains(got, u) {
			t.Errorf("unexpected %q in:\n%s", u, got)
		}
	}
}

// holes are the placeholders of Like.
var holes = strings.NewReplacer("<ms>", `\d+(\.\d)? m?s`, "<size>", `\d+(\.\d)? (bytes|kB|MB|GB)`, "<n>", `\d+(\.\d+)?`)

// Like reports a got that is not want as a whole, where <ms> stands for a duration, <size> for a size and <n> for a
// number.
func Like(t testing.TB, got, want string, what ...any) {
	t.Helper()
	if !regexp.MustCompile("^" + holes.Replace(regexp.QuoteMeta(want)) + "$").MatchString(got) {
		t.Errorf("%sgot:\n%s\nwant:\n%s", label(what), got, want)
	}
}

// Match reports each regular expression of want that matches nothing in got; ^ and $ stand for the ends of a line.
func Match(t testing.TB, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !regexp.MustCompile("(?m)" + w).MatchString(got) {
			t.Errorf("no match for %s in:\n%s", w, got)
		}
	}
}

func label(what []any) string {
	if len(what) == 0 {
		return ""
	}
	return fmt.Sprint(what...) + ": "
}

func show(v any) string {
	if s, ok := v.(string); ok {
		return fmt.Sprintf("%q", s)
	}
	return fmt.Sprintf("%+v", v)
}

// Eventually waits for ok, and stops the test when it is still false after 20 seconds. what names the thing awaited.
func Eventually(t testing.TB, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("still waiting for %s", what)
			return
		}
	}
}

// Swap sets *p to v until the test ends.
func Swap[T any](t testing.TB, p *T, v T) {
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

// Buffer is a bytes.Buffer that several goroutines can use.
type Buffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write appends p.
func (b *Buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String returns what was written so far.
func (b *Buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Log returns the buffer that receives the log lines of the process until the test ends, without a timestamp, as the
// server writes them.
func Log(t testing.TB) *Buffer {
	b := &Buffer{}
	w, flags := log.Writer(), log.Flags()
	log.SetOutput(b)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(w)
		log.SetFlags(flags)
	})
	return b
}
