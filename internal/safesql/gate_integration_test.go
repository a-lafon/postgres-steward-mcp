//go:build integration

package safesql

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testpg"
)

// gate runs Check then Gate on sql, and returns the rule and the text of the refusal on two lines, or "".
func gate(t *testing.T, tx pgx.Tx, sql, allow string, executes bool) string {
	t.Helper()
	st, err := Check(sql, policy(t, allow, ""))
	test.NoErr(t, err)
	if err := Gate(context.Background(), tx, st.Unresolved, executes); err != nil {
		return outcome(Statement{}, err) + "\n" + err.Error()
	}
	return ""
}

// The gate refuses a function that the server does not ship when it is SECURITY DEFINER, or VOLATILE, cleared by no review
// and executed.
func TestGate(t *testing.T) {
	tx := testpg.Tx(t, testpg.Fresh(t, `
		CREATE EXTENSION hypopg;
		CREATE FUNCTION stab() RETURNS int STABLE RETURN 1;
		CREATE FUNCTION vol() RETURNS int RETURN 1;
		CREATE SCHEMA off_path;
		CREATE FUNCTION off_path.hidden() RETURNS int RETURN 1;
		CREATE FUNCTION def() RETURNS int STABLE SECURITY DEFINER RETURN 1;
		CREATE FUNCTION vol_def() RETURNS int SECURITY DEFINER RETURN 1;
		-- Built-in names: with the arguments of the built-in function, with others, and of SQL/JSON syntax.
		CREATE FUNCTION random() RETURNS int RETURN 1;
		CREATE FUNCTION random(int) RETURNS int RETURN 1;
		CREATE FUNCTION public.json_value(text, text) RETURNS int STABLE SECURITY DEFINER RETURN 1;
		-- A name written as a field, (expr).f, passes one value: two() cannot be called so.
		CREATE FUNCTION field(text) RETURNS int STABLE SECURITY DEFINER RETURN 1;
		CREATE FUNCTION defaults(text, int DEFAULT 1, int DEFAULT 2) RETURNS int RETURN 1;
		CREATE FUNCTION many(VARIADIC text[]) RETURNS int RETURN 1;
		CREATE FUNCTION two(text, int) RETURNS int RETURN 1;
		-- An aggregate runs its support functions, which its own row of pg_proc does not describe.
		CREATE FUNCTION step(int, int) RETURNS int IMMUTABLE RETURN 1;
		CREATE FUNCTION step_vol(int, int) RETURNS int RETURN 1;
		CREATE FUNCTION step_def(int, int) RETURNS int STABLE SECURITY DEFINER RETURN 1;
		CREATE FUNCTION final_def(int) RETURNS int STABLE SECURITY DEFINER RETURN 1;
		CREATE AGGREGATE agg(int) (STYPE = int, SFUNC = step);
		CREATE AGGREGATE agg_builtin(int) (STYPE = int, SFUNC = int4larger);
		CREATE AGGREGATE agg_vol(int) (STYPE = int, SFUNC = step_vol);
		CREATE AGGREGATE agg_def(int) (STYPE = int, SFUNC = step_def);
		CREATE AGGREGATE agg_final(int) (STYPE = int, SFUNC = step_def, FINALFUNC = final_def);
		CREATE AGGREGATE agg_combine(int) (STYPE = int, SFUNC = step, COMBINEFUNC = step_def);
		CREATE AGGREGATE agg_moving(int) (STYPE = int, SFUNC = step, MSTYPE = int, MSFUNC = step_def, MINVFUNC = step);
		CREATE AGGREGATE agg_activity(int) (STYPE = int, SFUNC = int4larger, FINALFUNC = pg_stat_get_backend_activity)`))

	const ( // $ is the name that the rule ends with
		denied   = "function $() is not allowed"
		definer  = " is SECURITY DEFINER, so it runs with the rights of its owner, not those of the server's role; pass --allow-function $ to call it anyway"
		volatile = " is VOLATILE and was not reviewed, so a read-only transaction cannot undo what it may do; declare it STABLE if it only reads, " +
			"or pass --allow-function $"
		field = " (written alias.$ or (expr).$, it calls $(expr) when there is no column $; to read a column of that name, select it without a qualifier, " +
			"from a subquery if needed)"
		aggregate = "() (run by the aggregate $())"
	)
	for _, tt := range []struct{ sql, rule, text string }{
		{"SELECT vol()", "volatile:vol", "$()" + volatile},
		{"SELECT public.vol()", "volatile:public.vol", "$()" + volatile},
		{"SELECT off_path.hidden()", "volatile:off_path.hidden", "$()" + volatile},
		// Which overload is called depends on the arguments: a built-in candidate must not stand for the whole name.
		{"SELECT random()", "volatile:random", "$()" + volatile},
		{"SELECT random(1)", "volatile:random", "$()" + volatile},
		{"SELECT x.defaults FROM upper('a') AS x", "volatile:defaults", "$()" + volatile + field},
		{"SELECT ('a'::text).many", "volatile:many", "$()" + volatile + field},
		{"SELECT agg_vol(1)", "volatile:agg_vol", "step_vol" + aggregate + volatile},
		{"SELECT def()", "security-definer:def", "$()" + definer},
		{"SELECT vol_def()", "security-definer:vol_def", "$()" + definer},
		// PostgreSQL 16 and older call this function for json_value(x, '$'), which the parser reads as SQL/JSON syntax.
		{"SELECT json_value('a', '$')", "security-definer:json_value", "$()" + definer},
		{"SELECT ('a'::text).field", "security-definer:field", "$()" + definer + field},
		{"SELECT agg_def(1)", "security-definer:agg_def", "step_def" + aggregate + definer},
		{"SELECT public.agg_final(1)", "security-definer:public.agg_final", "final_def" + aggregate + definer},
		{"SELECT agg_combine(1)", "security-definer:agg_combine", "step_def" + aggregate + definer},
		{"SELECT agg_moving(1) OVER (ROWS 1 PRECEDING)", "security-definer:agg_moving", "step_def" + aggregate + definer},
		{"SELECT (42::bigint).pg_try_advisory_lock", "function:pg_try_advisory_lock", denied + field},
		{"SELECT (42::bigint).pg_try_advisory_lock.text", "function:pg_try_advisory_lock", denied + field},
		{"SELECT x.ts_stat FROM upper('select 1') AS x", "function:ts_stat", denied + field},
		// The name rules never see a built-in support function: one that is not immutable is refused as a denied name.
		{"SELECT agg_activity(1)", "function:agg_activity", "function pg_stat_get_backend_activity" + aggregate + " is not allowed; " +
			"pass --allow-function $ to call the aggregate anyway"},
	} {
		kind, name, _ := strings.Cut(tt.rule, ":")
		want := tt.rule + "\nrestricted mode: " + strings.ReplaceAll(tt.text, "$", name)
		test.Equal(t, gate(t, tx, tt.sql, "", true), want, tt.sql)
		test.Equal(t, gate(t, tx, tt.sql, name, true), "", tt.sql, " allowed by the user")
		if kind == "volatile" {
			want = "" // the planner evaluates no volatile function
		}
		test.Equal(t, gate(t, tx, tt.sql, "", false), want, tt.sql, " only planned")
	}

	for _, sql := range []string{
		"SELECT now()", "SELECT hypopg_reset()", "SELECT stab()", "SELECT hidden(), nowhere()", "SELECT json_scalar(1), json_array(1, 2)",
		"SELECT sum(x), array_agg(x) FROM v", "SELECT agg(1)", "SELECT agg_builtin(1)", "SELECT c.oid, c.relname, (c).relkind FROM pg_class c",
		"SELECT x.two FROM upper('a') AS x", "SELECT l.http_status FROM (VALUES (200)) AS l(http_status)",
	} {
		test.Equal(t, gate(t, tx, sql, "", true), "", sql)
	}

	// A refusal lists every call it is about, and SECURITY DEFINER comes before VOLATILE.
	test.Equal(t, gate(t, tx, "SELECT vol(), def(), stab(), public.def()", "", true),
		"security-definer:def\nrestricted mode: def(), public.def()"+strings.ReplaceAll(definer, "$", "def"))

	test.NoErr(t, tx.Rollback(context.Background()))
	test.Err(t, Gate(context.Background(), tx, funcRefs("now"), true), "restricted mode: cannot classify the functions of the query: tx is closed")
}

// The legitimate statements, which TestCorpora runs through the name rules, pass the gate too.
func TestLegitCorpusPassesTheGate(t *testing.T) {
	tx, gated := testpg.Tx(t, testpg.RO(t)), 0
	for _, c := range test.Corpus(t, "legit.sql") {
		st, err := Check(c.SQL, policy(t, "", ""))
		test.NoErr(t, err)
		if st.Executes() && len(st.Unresolved) > 0 {
			gated++
		}
		if err := Gate(context.Background(), tx, st.Unresolved, st.Executes()); err != nil {
			t.Errorf("%s: %v", c.ID, err)
		}
	}
	if gated == 0 {
		t.Error("no statement of the corpus reaches the gate")
	}
}

// TestCatalogVolatileClassified fails when a volatile function of pg_catalog is neither denied nor reviewed, for
// instance one added by a new PostgreSQL major. A denylist holds only if every built-in function with side effects is
// known; stable and immutable functions cannot write, so only volatile ones need a decision.
func TestCatalogVolatileClassified(t *testing.T) {
	p, reviewed := policy(t, "", ""), reviewedBuiltins(t)
	// A function with an internal argument cannot be called from SQL.
	for _, name := range testpg.Get[[]string](t, testpg.Conn(t, testpg.RO(t)), `SELECT array_agg(DISTINCT proname::text) FROM pg_proc
		WHERE pronamespace = 'pg_catalog'::regnamespace AND prokind <> 'p' AND provolatile = 'v'
		  AND NOT 'internal'::regtype = ANY (proargtypes::oid[])`) {
		if !reviewed[name] && !deniedName(p, name) {
			t.Errorf("volatile function %s of pg_catalog neither denied nor reviewed: add it to builtinDeny, or to "+
				"testdata/safesql/catalog_volatile.txt with the reason it is safe", name)
		}
	}
}
