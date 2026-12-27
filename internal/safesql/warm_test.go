package safesql

import (
	"os"
	"os/exec"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

// Each case runs in a process of its own, where no other test has warmed the parser.
func TestWarm(t *testing.T) {
	const env = "SAFESQL_WARM_CASE"
	check := func() { test.Equal(t, outcome(Check("SELECT 1", policy(t, "", ""))), "") }
	cases := map[string]func(){
		"returns at once": func() {
			start := time.Now()
			Warm()
			// A synchronous warm-up compiles the WASM module: about 0.7s, 9s under -race. 100ms leaves room for a loaded runner.
			if d := time.Since(start); d > 100*time.Millisecond {
				t.Errorf("Warm took %v, want under 100ms", d)
			}
		},
		"concurrent": func() {
			var wg sync.WaitGroup
			for range 10 {
				wg.Go(Warm)
				wg.Go(check)
			}
			wg.Wait()
		},
		"releases the compile garbage": func() {
			check() // the first parse, not Warm, triggers the compile; it must release too
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			// Without the release the compile leaves ~250 MB retained; with it, the live heap (~8 MB) plus runtime overhead stays
			// far below the bound.
			const bound = 64 << 20
			if held := m.HeapSys - m.HeapReleased; held > bound {
				t.Errorf("heap held after warm-up = %d MB, want under %d MB", held>>20, bound>>20)
			}
		},
	}
	if name := os.Getenv(env); name != "" {
		cases[name]()
		return
	}
	for name := range cases {
		cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), env+"="+name)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
	}
}

func BenchmarkParse(b *testing.B) {
	cases := test.Corpus(b, "legit.sql")
	_, err := parse("SELECT 1") // warms the parser
	test.NoErr(b, err)
	for i := 0; b.Loop(); i++ {
		_, err := parse(cases[i%len(cases)].SQL)
		test.NoErr(b, err)
	}
}
