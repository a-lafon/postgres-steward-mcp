package indexadv

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

// offer is a candidate index with a made-up effect: it multiplies the cost of the workload by factor. Of the indexes
// that start with the same column, only the best one counts.
type offer struct {
	cols   string
	factor float64
	mb     int64 // -1 when hypopg cannot create the index
	apart  bool  // no query uses its columns together
}

// runSearch runs the search on a workload that costs base, over tables of 100 MB. It returns the picks, then
// "partial" and "small" when the search reports them. After calls prices or sizes, every one fails with fail.
func runSearch(offers []offer, base float64, maxMB int64, calls int, fail error) (string, error) {
	var cands []candidate
	cols, byKey := map[string]*column{}, map[string]offer{}
	for _, o := range offers {
		c := candidate{key: o.cols, together: !o.apart}
		for name := range strings.SplitSeq(o.cols, ",") {
			if cols[name] == nil {
				cols[name] = &column{Name: name}
			}
			c.Cols = append(c.Cols, cols[name])
		}
		cands, byKey[o.cols] = append(cands, c), o
	}
	spent := func() error {
		if calls--; calls < 0 {
			return fail
		}
		return nil
	}
	s := search{baseSize: 100 * mebibyte, maxBytes: maxMB * mebibyte}
	s.cost = func(set []candidate) (float64, error) {
		best := map[*column]float64{}
		for _, c := range set {
			if f, ok := best[c.Cols[0]]; !ok || byKey[c.key].factor < f {
				best[c.Cols[0]] = byKey[c.key].factor
			}
		}
		cost := base
		for _, f := range best {
			cost *= f
		}
		return cost, spent()
	}
	s.size = func(c candidate) (int64, error) {
		if byKey[c.key].mb < 0 {
			return 0, errUnusable
		}
		return byKey[c.key].mb * mebibyte, spent()
	}
	picks, partial, small, err := s.run(cands)
	var got []string
	for _, p := range picks {
		got = append(got, p.cand.key)
	}
	if partial {
		got = append(got, "partial")
	}
	if small {
		got = append(got, "small")
	}
	return strings.Join(got, " "), err
}

func TestSearch(t *testing.T) {
	for name, tc := range map[string]struct {
		offers []offer
		maxMB  int64
		want   string
	}{
		"gain below 10%":              {[]offer{{"a", 0.91, 1, false}}, 100, ""},
		"gain of 10%":                 {[]offer{{"a", 0.9, 1, false}}, 100, "a"},
		"largest gain first":          {[]offer{{"a", 0.5, 1, false}, {"b", 0.1, 1, false}}, 100, "b a"},
		"first of equals":             {[]offer{{"b", 0.5, 1, false}, {"a", 0.5, 1, false}}, 100, "b a"},
		"second gain below 10%":       {[]offer{{"a", 0.5, 1, false}, {"b", 0.95, 1, false}}, 100, "a"},
		"gain not worth the space":    {[]offer{{"a", 0.85, 10, false}}, 100, ""},
		"over the size budget":        {[]offer{{"a", 0.1, 6, false}, {"b", 0.5, 5, false}}, 5, "b"},
		"sizes add up":                {[]offer{{"a", 0.1, 3, false}, {"b", 0.5, 3, false}}, 5, "a"},
		"unusable":                    {[]offer{{"a", 0.1, -1, false}, {"b", 0.5, 1, false}}, 100, "b"},
		"no plan with the index":      {[]offer{{"a", math.Inf(1), 1, false}, {"b", 0.5, 1, false}}, 100, "b"},
		"second gain below 1% of all": {[]offer{{"a", 0.05, 1, false}, {"b", 0.85, 1, false}}, 100, "a small"},
		"second gain above 1% of all": {[]offer{{"a", 0.5, 1, false}, {"b", 0.9, 1, false}}, 100, "a b"},
		"neither worth the space":     {[]offer{{"a", 0.05, 1, false}, {"b", 0.85, 20, false}}, 100, "a"},
		"small gain gone with b":      {[]offer{{"a", 0.05, 1, false}, {"b", 0.5, 1, false}, {"b,c", 0.85, 1, true}}, 100, "a b"},

		"widened within 2%":        {[]offer{{"a", 0.1, 1, false}, {"a,b", 0.101, 2, false}}, 100, "a,b"},
		"not widened beyond 2%":    {[]offer{{"a", 0.1, 1, false}, {"a,b", 0.103, 2, false}}, 100, "a"},
		"not used together":        {[]offer{{"a", 0.1, 1, false}, {"a,b", 0.1, 2, true}}, 100, "a"},
		"widest over the budget":   {[]offer{{"a", 0.1, 1, false}, {"a,b", 0.1, 5, false}, {"a,b,c", 0.1, 6, false}}, 5, "a,b"},
		"widest unusable":          {[]offer{{"a", 0.1, 1, false}, {"a,b", 0.1, -1, false}}, 100, "a"},
		"widened twice":            {[]offer{{"a", 0.1, 1, false}, {"a,b", 0.1, 2, false}, {"a,b,c", 0.1, 3, false}}, 100, "a,b,c"},
		"widened to the cheapest":  {[]offer{{"a", 0.1, 1, false}, {"a,b", 0.1, 20, false}, {"a,c", 0.09, 20, false}}, 100, "a,c"},
		"widened to the first":     {[]offer{{"a", 0.1, 1, false}, {"a,b", 0.1, 20, false}, {"a,c", 0.1, 20, false}}, 100, "a,b"},
		"other leading column":     {[]offer{{"a", 0.1, 1, false}, {"b,a", 0.2, 2, false}}, 100, "a b,a"},
		"widened size in the sum":  {[]offer{{"a", 0.1, 1, false}, {"a,b", 0.1, 4, false}, {"c", 0.5, 2, false}}, 5, "a,b"},
		"widened cost is the next": {[]offer{{"a", 0.1, 1, false}, {"a,b", 0.05, 45, false}, {"c", 0.5, 1, false}}, 100, "a,b c"},
	} {
		got, err := runSearch(tc.offers, 1000, tc.maxMB, math.MaxInt, nil)
		test.NoErr(t, err)
		test.Equal(t, got, tc.want, name)
	}
	got, err := runSearch([]offer{{"a", 0.5, 1, false}}, 0, 100, math.MaxInt, nil)
	test.NoErr(t, err)
	test.Equal(t, got, "", "a workload that costs nothing")
}

// The search stops at the first price or size it cannot get: at the time budget with what it picked so far, on any
// other error with that error.
func TestSearchStops(t *testing.T) {
	offers := []offer{{"a", 0.1, 1, false}, {"a,b", 0.1, 2, false}}
	// The calls: the base cost, two for each of the two candidates, two to widen, then the end since none is left.
	for calls, want := range []string{"", "partial", "partial", "partial", "partial", "a partial", "a partial", "a,b"} {
		got, err := runSearch(offers, 1000, 100, calls, errBudget)
		if calls == 0 {
			test.Equal(t, err, errBudget)
			continue
		}
		test.NoErr(t, err)
		test.Equal(t, got, want, calls)
	}
	boom := errors.New("boom")
	for calls := range 7 {
		_, err := runSearch(offers, 1000, 100, calls, boom)
		test.Equal(t, err, boom, calls)
	}
}
