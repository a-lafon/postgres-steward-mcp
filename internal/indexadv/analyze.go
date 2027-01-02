package indexadv

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/config"
	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/hypo"
	"github.com/a-lafon/postgres-steward-mcp/internal/safesql"
)

// timeBudget is the time the search may take, from the start of the call. A variable, so that tests can lower it.
var timeBudget = 30 * time.Second

// result is the computed answer of an analysis, rendered by render.go.
type result struct {
	Workload    bool     // the queries come from pg_stat_statements
	All         []*query // with the ones that are skipped
	Queries     []*query // the analyzed ones
	NoColumns   bool     // the queries have no condition column an index could serve
	Base, Final float64  // weighted cost of the workload, before and after the picks
	Picks       []pick
	Candidates  int
	Partial     bool       // the time budget ended the search
	BelowShare  bool       // a further index was refused for gaining less than minShare of the base cost
	Unserved    []unserved // unselected indexes that would serve a query the picks leave unserved
	Hidden      int        // workload statements whose text the role may not read, left out of the analysis
	Role        string
	Replica     string // db.ReplicaNote, for a workload
	Elapsed     time.Duration
}

// advisor holds what both tools share.
type advisor struct {
	cfg    *config.Config
	policy *safesql.Policy
	db     *db.DB
}

// run analyzes the given queries, or the workload when there are none, in one read-only transaction and renders the
// answer.
func (a *advisor) run(ctx context.Context, queries []string, in workloadArgs) (string, error) {
	maxBytes, err := in.maxBytes()
	if err != nil {
		return "", err
	}
	start := time.Now()
	info, err := a.db.Info(ctx)
	if err != nil {
		return "", err
	}
	if err := hypo.Require(info, "index analysis needs"); err != nil {
		return "", err
	}
	res := result{Workload: queries == nil}
	if res.Workload {
		if err := info.RequireStatements("analyze_workload_indexes", 9); err != nil { // the workload query filters on toplevel
			return "", err
		}
	}
	for _, sql := range queries {
		res.All = append(res.All, &query{SQL: sql, Weight: 1})
	}
	err = a.db.ReadOnly(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if res.Workload {
			var err error
			if res.All, res.Hidden, err = loadWorkload(ctx, tx); err != nil {
				return err
			}
			if res.Replica, err = db.ReplicaNote(ctx, tx); err != nil {
				return err
			}
		}
		if res.Hidden > 0 {
			if err := tx.QueryRow(ctx, "SELECT current_user::text").Scan(&res.Role); err != nil {
				return err
			}
		}
		return a.analyze(ctx, tx, &res, start.Add(timeBudget), maxBytes)
	})
	if err != nil {
		return "", err
	}
	// A workload whose every text is hidden is not empty: it goes on to say that no query could be analyzed.
	if len(res.All) == 0 && res.Hidden == 0 {
		return res.Replica + fmt.Sprintf("No query in pg_stat_statements for this database has calls >= %d and mean time >= %v ms.", minCalls, minMeanMs), nil
	}
	res.Elapsed = time.Since(start)
	return res.Replica + render(res, a.cfg.MaxBytes-len(res.Replica)), nil
}

func (a *advisor) analyze(ctx context.Context, tx pgx.Tx, res *result, deadline time.Time, maxBytes int64) error {
	qs, err := a.intake(ctx, tx, res.All)
	if err != nil {
		return err
	}
	tables, err := resolve(ctx, tx, qs)
	if err != nil {
		return err
	}
	for _, q := range bind(qs, tables) {
		plan, err := hypo.Explain(ctx, tx, q.SQL, nil, false)
		if err != nil {
			if err := fatal(ctx, err); err != nil {
				return err
			}
			q.skipped = err
			continue
		}
		q.cost = plan.Root.TotalCost
		q.base = q.Weight * q.cost
		res.Queries = append(res.Queries, q)
	}
	if len(res.Queries) == 0 {
		return nil
	}

	used, err := collectUse(res.Queries, tables)
	if err != nil {
		return err
	}
	if len(used) == 0 {
		res.NoColumns = true
		return nil
	}
	existing, err := existingIndexes(ctx, tx, used)
	if err != nil {
		return err
	}
	cands := candidates(used, existing)
	res.Candidates = len(cands)
	baseSize, err := checkAnalyzed(cands)
	if err != nil {
		return err
	}

	m := &costModel{tx: tx, queries: res.Queries, deadline: deadline, costs: map[string]float64{}, sizes: map[string]int64{}}
	if res.Base, err = m.total(ctx, nil); err != nil {
		return err
	}
	s := search{
		cost:     func(set []*candidate) (float64, error) { return m.total(ctx, set) },
		size:     func(c *candidate) (int64, error) { return m.size(ctx, c) },
		base:     res.Base,
		baseSize: baseSize,
		maxBytes: maxBytes,
	}
	res.Picks, res.BelowShare, err = s.run(cands)
	res.Partial = errors.Is(err, errBudget)
	if err != nil && !res.Partial {
		return err
	}
	if len(res.Picks) == 0 {
		return nil
	}
	res.Final = res.Picks[len(res.Picks)-1].cost
	set, _ := indexes(res.Picks)
	for _, q := range res.Queries {
		cost, err := m.queryCost(ctx, q, set)
		if err != nil {
			return err
		}
		q.final = q.Weight * cost
	}
	return findUnserved(ctx, m, res, cands, maxBytes)
}

// checkAnalyzed returns the total size of the candidate tables. It fails when one of them has never been analyzed.
func checkAnalyzed(cands []*candidate) (size int64, err error) {
	var never []string
	for i, c := range cands {
		if i > 0 && c.Table == cands[i-1].Table { // the candidates come table by table
			continue
		}
		size += c.Table.Size
		if !c.Table.Analyzed {
			never = append(never, c.Table.Schema+"."+c.Table.Name)
		}
	}
	if len(never) > 0 {
		slices.Sort(never)
		return 0, fmt.Errorf("tables never analyzed: %s; run ANALYZE on them first", strings.Join(never, ", "))
	}
	return size, nil
}
