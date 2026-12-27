package safesql

import (
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

func TestRewriteTypedParams(t *testing.T) {
	p := policy(t, "", "")
	for sql, want := range map[string]string{
		"SELECT count(*) FROM events WHERE created_at < now() - interval $1": "SELECT count(*) FROM events WHERE created_at < now() - $1::interval",
		"SELECT interval $1 year, INTERVAL $2 DAY, interval $3 second(3), interval(3) $4, interval $5 day to second": "SELECT $1::interval year, " +
			"$2::INTERVAL DAY, $3::interval second(3), $4::interval(3), $5::interval day to second",
		"SELECT timestamp with time zone $1, timestamp without time zone $2, timestamp(3) with time zone $3, time with time zone $4, time $5": "SELECT " +
			"$1::timestamp with time zone, $2::timestamp without time zone, $3::timestamp(3) with time zone, $4::time with time zone, $5::time",
		"SELECT date $1, uuid $2, numeric $3 + numeric(5,2) $4, double precision $5, id = (int4 $6) OR id = - int4 $7": "SELECT $1::date, $2::uuid, " +
			"$3::numeric + $4::numeric(5,2), $5::double precision, id = ($6::int4) OR id = - $7::int4",
		"SELECT character varying $1, national character varying $2, bit varying $3, nchar varying(2) $4, char(2) $5": "SELECT " +
			"$1::character varying, $2::national character varying, $3::bit varying, $4::nchar varying(2), $5::char(2)",
		`SELECT pg_catalog.int4 $1, public.mytype $2, t.interval $3, a.b.c $4, "my type" $5`: `SELECT $1::pg_catalog.int4, $2::public.mytype, ` +
			`$3::t.interval, $4::a.b.c, $5::"my type"`,
		"SELECT * FROM t WHERE a = $1 AND b BETWEEN timestamptz $2 AND timestamptz $3 AND c < now() - interval $4 ORDER BY $5 LIMIT $6": "SELECT * FROM t " +
			"WHERE a = $1 AND b BETWEEN $2::timestamptz AND $3::timestamptz AND c < now() - $4::interval ORDER BY $5 LIMIT $6",
		"SELECT 1\n  WHERE x < interval /* a */ $1 -- b\n    second(3)": "SELECT 1\n  WHERE x < $1::interval -- b\n    second(3)",
		// The check refuses the text that will run as it refuses the one it comes from.
		"SELECT pg_read_file(text $1)":                                      "SELECT pg_read_file($1::text)",
		"SELECT 1 WHERE interval $1 > (SELECT pg_read_file('x'))::interval": "SELECT 1 WHERE $1::interval > (SELECT pg_read_file('x'))::interval",
		"SELECT interval $1 day, pg_terminate_backend(1)":                   "SELECT $1::interval day, pg_terminate_backend(1)",
		"DELETE FROM events WHERE created_at < now() - interval $1":         "DELETE FROM events WHERE created_at < now() - $1::interval",
		"SELECT interval $1 INTO t":                                         "SELECT $1::interval INTO t",
		"SELECT interval $1, 'pg_read_file(date $1)'":                       "SELECT $1::interval, 'pg_read_file(date $1)'",
	} {
		got := RewriteTypedParams(sql)
		test.Equal(t, got, want)
		test.Equal(t, outcome(Check(got, p)), outcome(Check(sql, p)), sql)
	}

	for _, sql := range []string{
		"SELECT interval '1 day'", "SELECT $1::interval", "SELECT 'interval $1', E'date $1', $q$ interval $1 $q$", `SELECT "interval $1" FROM t`,
		"SELECT 1 -- interval $1\n", "SELECT 1 /* interval $1 */", "SELECT 'unterminated interval $1", "SELECT interval $1; DROP TABLE events",
		"SELECT interval $1 FROM WHERE",
		// These keywords are no type.
		"SELECT * FROM t LIMIT $1 OFFSET $2", "SELECT 1 WHERE $1 AND NOT $2 OR $3", "SELECT * FROM t ORDER BY $1", "SELECT * FROM t FETCH FIRST $1 ROWS ONLY",
		"SELECT 1 WHERE x BETWEEN $1 AND $2", "SELECT now() AT TIME ZONE $1", "SELECT 1 WHERE a LIKE $1 ESCAPE $2", "SELECT 1 WHERE a LIKE $1 OR a ILIKE $2",
		"SELECT sum(x) OVER (ORDER BY y ROWS $1 PRECEDING) FROM t", "SELECT CASE $1 WHEN 1 THEN 2 END", "SELECT now() - interval($1)", "SELECT a. $1",
		"SELECT json_object('a' VALUE $1)", "SELECT json_query('{}', '$.a' PASSING $1 AS x)", "SELECT xmlparse(content $1)",
		"SELECT xmlserialize(document $1 AS text)",
		// char 'abc' keeps the three characters, 'abc'::char only the first one.
		"SELECT char $1", "SELECT national char $1", "SELECT bit $1",
	} {
		test.Equal(t, RewriteTypedParams(sql), sql)
	}
}

func TestHasParams(t *testing.T) {
	for sql, want := range map[string]bool{
		"SELECT * FROM t WHERE a = $1 LIMIT $2": true, "SELECT $1::int": true, "SELECT now() - interval $1": true, "SELECT 1 /* $1 */, $2": true,
		"": false, "SELECT 1": false, "SELECT '$1'": false, "SELECT 'it''s $1'": false, "SELECT $$text $1$$": false, "SELECT $q$ $1 $q$ || $$a$$": false,
		`SELECT 1 AS "$1"`: false, "SELECT 1 -- $1": false, "SELECT 1 /* $1 */": false, "SELECT $a$ unterminated": false,
	} {
		test.Equal(t, HasParams(sql), want, sql)
	}
}
