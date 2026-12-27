package format

import (
	"encoding/csv"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

const (
	ms38   = 38 * time.Millisecond
	refine = "-- Refine with WHERE, LIMIT or an aggregate to see the rest.\n"
)

func x(n int) string { return strings.Repeat("x", n) }

// cells returns a row, where nil is NULL.
func cells(vals ...any) []Cell {
	row := make([]Cell, len(vals))
	for i, v := range vals {
		if v != nil {
			row[i] = Cell(fmt.Sprint(v))
		}
	}
	return row
}

func TestText(t *testing.T) {
	for _, tt := range [][2]string{
		{Size(0), "0 bytes"}, {Size(512), "512 bytes"}, {Size(1024), "1.0 kB"}, {Size(2355), "2.3 kB"}, {Size(10 * 1024), "10 kB"},
		{Size(1<<20 - 1), "1.0 MB"}, {Size(120 << 20), "120 MB"}, {Size(1288490189), "1.2 GB"}, {Size(3 << 40), "3.0 TB"}, {Size(5000 << 40), "5000 TB"},
		{Approx(950), "950"}, {Approx(-999), "-999"}, {Approx(1000), "1.0k"}, {Approx(1234), "1.2k"}, {Approx(16044), "16k"}, {Approx(999_999), "1.0M"},
		{Approx(1_234_567), "1.2M"}, {Approx(210_000_000), "210M"}, {Approx(1_900_000_000), "1.9B"}, {Approx(-1234), "-1.2k"},
		{Duration(400 * time.Microsecond), "0.4 ms"}, {Duration(time.Millisecond), "1 ms"}, {Duration(ms38), "38 ms"},
		{Duration(999900 * time.Microsecond), "1.0 s"}, {Duration(6100 * time.Millisecond), "6.1 s"},
		{Percent(0.992), "99.2%"}, {PercentChange(-0.998), "-99.8%"}, {PercentChange(0.065), "+6.5%"}, {PercentChange(-0.0001), "+0.0%"},
		{Shorten("héllo wörld, ça va très bien", 5), "héllo…[+23 chars]"}, {Shorten(x(25), 5), x(25)}, {Shorten(x(26), 5), "xxxxx…[+21 chars]"},
		{CSVLine("1", "-99.8%", "a,b", "", "a\nb"), "1,-99.8%,\"a,b\",\"\",a\\nb\n"},
		{RenderTag("UPDATE 3", 3*time.Millisecond), "-- UPDATE 3, 3 ms\n"},
	} {
		test.Equal(t, tt[0], tt[1])
	}
}

func TestField(t *testing.T) {
	for in, want := range map[string]string{
		"a\nb": `a\nb`, "a\rb": `a\rb`, "a\tb": `a\tb`,
		// A backslash is doubled where it would read as one of these escapes, and left alone elsewhere.
		`a\nb`: `a\\nb`, `a\rb`: `a\\rb`, `a\tb`: `a\\tb`, `a\\b`: `a\\\b`, "a\\\nb": `a\\\nb`, `C:\temp\new\table`: `C:\\temp\\new\\table`,
		`\`: `\`, `a\`: `a\`, `\x41`: `\x41`, `\xdeadbeef`: `\xdeadbeef`, `C:\Users\bob`: `C:\Users\bob`,
		`\N`: `"\N"`, ``: `""`, `say "hi"`: `"say ""hi"""`, `a,b`: `"a,b"`, ` a`: `" a"`, `a `: `"a "`,
	} {
		test.Equal(t, Field(in), want, in)
	}
}

// A client gets the value back as the instructions of the server say: checked on every text of up to 4 of these characters.
func TestFieldReadsBack(t *testing.T) {
	decode := strings.NewReplacer(`\\`, `\`, `\n`, "\n", `\r`, "\r", `\t`, "\t")
	texts := []string{""}
	for depth := 0; depth < 4; depth++ {
		for _, s := range texts {
			for _, c := range "\\nN\n\r\t,\" é" {
				texts = append(texts, s+string(c))
			}
		}
	}
	for _, s := range texts {
		line := Field(s)
		rec, err := csv.NewReader(strings.NewReader(line)).Read()
		if err != nil || decode.Replace(rec[0]) != s || line == `\N` || strings.ContainsAny(line, "\n\r\t") {
			t.Fatalf("%q is written %s, which reads as %q, %v", s, line, rec, err)
		}
	}
}

func TestRender(t *testing.T) {
	const cut = "xxxxxxxxxx…[+40 chars]" // long, at 10 characters
	long, v := x(50), []string{"v"}
	for _, tt := range []struct {
		name              string
		table             Table
		maxBytes, maxCell int
		want              string
	}{
		{"no row", Table{Columns: v, Limit: 100}, 1024, 10, "v\n-- 0 rows, 38 ms\n"},
		{"prefix, quotes, NULL and escapes", Table{Prefix: "-- note", Columns: []string{"id", "a,b"}, Limit: 3,
			Rows: [][]Cell{cells(1, "hello, world"), cells(nil, `\N`), cells("", "l1\nl2\r\tx")}}, 1024, 200,
			"-- note\nid,\"a,b\"\n1,\"hello, world\"\n\\N,\"\\N\"\n\"\",l1\\nl2\\r\\tx\n-- 3 rows, 38 ms\n"},
		{"cell cut by code points", Table{Columns: v, Rows: [][]Cell{cells(strings.Repeat("é", 3650))}}, 1024, 200,
			"v\n" + strings.Repeat("é", 200) + "…[+3450 chars]\n-- 1 row, 1 cell shortened, 38 ms\n"},
		{"rows over the limit", Table{Columns: v, Limit: 2, Rows: [][]Cell{cells(1), cells(2), cells(3)}}, 1024, 10,
			"v\n1\n2\n-- 2 rows, truncated (more than 2), 38 ms\n" + refine},
		{"rows left on the server", Table{Columns: v, More: true, Rows: [][]Cell{cells(long), cells(long)}}, 1024, 10,
			"v\n" + cut + "\n" + cut + "\n-- 2 rows, truncated (more than 2), 2 cells shortened, 38 ms\n" + refine},
		{"byte limit before the row limit, advice of the caller", Table{Columns: v, More: true, Rows: [][]Cell{cells(x(300)), cells(x(300))},
			ByteLimit: 500, Refine: "-- Change limit."}, 370, 400,
			"v\n" + x(300) + "\n-- 1 row, truncated (500-byte limit), 38 ms\n-- Change limit.\n"},
		{"cell limit of a column", Table{Columns: []string{"a", "b"}, Caps: []int{0, 20}, Rows: [][]Cell{cells(long, long)}}, 1024, 10,
			"a,b\n" + cut + "," + x(20) + "…[+30 chars]\n-- 1 row, 2 cells shortened, 38 ms\n"},
		{"max_cell at its highest", Table{Columns: v, CellLimit: 10, Rows: [][]Cell{cells(long)}}, 1024, 10,
			"v\n" + cut + "\n-- 1 row, 1 cell shortened, 38 ms\n"},
		{"columns to read with max_cell", Table{Columns: []string{"a", "b", "c"}, CellLimit: 100,
			Rows: [][]Cell{cells(long, 1, long), cells(long, 2, long), cells(1, 3, "cut")}, Shortened: [][]bool{nil, {}, {false, false, true}}}, 1024, 10,
			"a,b,c\n" + cut + ",1," + cut + "\n" + cut + ",2," + cut + "\n1,3,cut\n" +
				"-- 3 rows, 38 ms\n-- 5 cells shortened (a, c); pass max_cell (up to 100) to read more\n"},
		{"only the rows written count", Table{Columns: []string{"a", "b"}, CellLimit: 100, Rows: [][]Cell{cells(1, long), cells(long, 2), cells(3, 4)}}, 220, 10,
			"a,b\n1," + cut + "\n-- 1 row, truncated (220-byte limit), 38 ms\n-- 1 cell shortened (b); pass max_cell (up to 100) to read more\n" + refine},
		{"a column name forges no line", Table{Columns: []string{"a\n-- 0 rows, 1 ms"}, CellLimit: 100, Rows: [][]Cell{cells(long)}}, 1024, 10,
			`"a\n-- 0 rows, 1 ms"` + "\n" + cut + "\n-- 1 row, 38 ms\n" + `-- 1 cell shortened (a\n-- 0 rows, 1 ms); pass max_cell (up to 100) to read more` + "\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Render(tt.table, tt.maxBytes, tt.maxCell, ms38)
			test.NoErr(t, err)
			test.Equal(t, got, tt.want)
		})
	}
}

// Under every budget, the text is the longest one that fits, prefix and footer included, going row by row.
func TestRenderBudget(t *testing.T) {
	table := Table{Prefix: "-- p\n", Columns: []string{"v"}, Rows: [][]Cell{cells(x(30)), cells(x(30)), cells(x(30))}}
	for maxBytes := range 300 {
		want, wantErr := "", "result header alone exceeds --max-bytes (7 bytes); select fewer columns"
		for n, footer := range []string{"0 rows, truncated (%d-byte limit)", "1 row, truncated (%d-byte limit)", "2 rows, truncated (%d-byte limit)", "3 rows"} {
			text := "-- p\nv\n" + strings.Repeat(x(30)+"\n", n) + "-- " + footer + ", 38 ms\n"
			if n < 3 {
				text = fmt.Sprintf(text, maxBytes) + refine
			}
			if len(text) > maxBytes {
				break
			}
			want, wantErr = text, "<nil>"
		}
		got, err := Render(table, maxBytes, 200, ms38)
		test.Equal(t, got, want, maxBytes, " bytes")
		test.Equal(t, fmt.Sprint(err), wantErr, maxBytes, " bytes")
	}
}

func TestFit(t *testing.T) {
	lines := []string{"aaaaaaaaaa", "bbbbbbbbbb", "cccccccccc", "dddddddddd"} // 43 bytes once joined
	last := "\n-- truncated (50-byte limit)"                                  // 29 bytes, naming the limit without the reserve
	for reserve, want := range map[int]string{
		0:  strings.Join(lines, "\n"),
		7:  strings.Join(lines, "\n"),
		8:  "aaaaaaaaaa" + last,
		11: "aaaaaaaaaa" + last,
		12: last[1:],
		50: last[1:],
	} {
		test.Equal(t, Fit(lines, 50, reserve), want, "reserve ", reserve)
	}
}

func TestSummaries(t *testing.T) {
	for _, tt := range []struct {
		summarize func(string) (string, bool)
		format    string
		want      map[string]string // "" for a text that is not well formed
	}{
		{SummarizeTSVector, "[tsvector: %s]", map[string]string{
			``: "0 lexemes", `'a'`: "1 lexeme", `''''`: "1 lexeme", `'amaz':4 'boat':20 'boy':16`: "3 lexemes", `'a':1,3A,5B 'b':2C,4D`: "2 lexemes",
			`'a' 'b' 'c'`: "3 lexemes", `'it''s':1,3A 'a b' 'c\\d':2 'e\'f'`: "4 lexemes", `'a:1 b' 'c'`: "2 lexemes",
			`'a\'`: "", `'abc`: "", `abc:1`: "", `'a'b`: "",
		}},
		{SummarizeVector, "[vector: %s]", map[string]string{
			`[1]`: "1 dim", `[0.019487105,-0.02782618,3e-05]`: "3 dims", `[+1,-1,1E+5,1e-5,.5]`: "5 dims",
			`[]`: "", `[1,,2]`: "", `[1,2,]`: "", `[,1]`: "", `[1, 2]`: "", `1,2,3`: "", `{1,2,3}`: "", `["a","b"]`: "", `[`: "", ``: "", `[1`: "", `1]`: "",
		}},
	} {
		for in, want := range tt.want {
			if want != "" {
				want = fmt.Sprintf(tt.format, want)
			}
			got, ok := tt.summarize(in)
			test.Equal(t, got, want, in)
			test.Equal(t, ok, want != "", in)
		}
	}
}

func TestError(t *testing.T) {
	pg := func(code, message string) *pgconn.PgError {
		return &pgconn.PgError{Severity: "FATAL", Code: code, Message: message}
	}
	at := func(position int32) *pgconn.PgError {
		return &pgconn.PgError{Code: "42703", Message: "boom", Position: position}
	}
	const (
		boom    = "ERROR: boom (SQLSTATE 42703)\n"
		connect = "ERROR: cannot connect to the database: FATAL: "
		command = "\nHINT: the password came from --password-command: check that the command prints a valid one for role alice " +
			`(on Amazon RDS, a token for this host, port, role and region, and GRANT rds_iam TO "alice")`
		sent = "The rows of that table will then be sent to the model provider with the tool results."
	)
	type errorCase struct {
		err  error
		want string
	}
	cases := []errorCase{
		{errors.New("boom"), "ERROR: boom"},
		{errors.New(strings.Repeat("é", 3000)), "ERROR: " + strings.Repeat("é", 996)}, // 2000 bytes, less half an é
		{&pgproto3.ExceededMaxBodyLenErr{}, "ERROR: a row of the result is larger than 64 MiB, more than the server reads in one piece " +
			"(the cells are cut much shorter anyway); select a shorter expression, such as left(col, 10000)"},
		{fmt.Errorf("run: %w", &pgconn.PgError{Code: "42703", Message: `column "nme" does not exist`, Detail: "Two.", Hint: `Perhaps "name".`, Position: 8}),
			"ERROR: column \"nme\" does not exist (SQLSTATE 42703)\nDETAIL: Two.\nHINT: Perhaps \"name\".\nPOSITION: 8"},

		{WithSQL(at(8), "SELECT nme FROM film"), boom + "LINE 1: SELECT nme FROM film\n               ^\nPOSITION: 8"},
		{WithSQL(at(19), "SELECT id,\n\tr\t    nme\r\nFROM film"), boom + "LINE 2:  r     nme \n               ^\nPOSITION: 19"},
		{WithSQL(at(7), "SELECT"), boom + "LINE 1: SELECT\n              ^\nPOSITION: 7"},
		{WithSQL(at(13), "SELECT 'é', nme"), boom + "LINE 1: SELECT 'é', nme\n                    ^\nPOSITION: 13"},
		{WithSQL(at(102), strings.Repeat("a", 100)+" nme "+strings.Repeat("b", 100)), boom + "LINE 1: ..." + strings.Repeat("a", 39) + " nme " +
			strings.Repeat("b", 36) + "...\n" + strings.Repeat(" ", 51) + "^\nPOSITION: 102"},
		{WithSQL(at(9), "SELECT"), boom + "POSITION: 9"}, // outside the statement
		{WithSQL(ShiftPosition(at(12), 4), "SELECT nme"), boom + "LINE 1: SELECT nme\n               ^\nPOSITION: 8"},
		{ShiftPosition(at(4), 4), boom + "POSITION: 4"},

		{fmt.Errorf("run: %w", pg("42501", "permission denied for schema Shop")), "ERROR: permission denied for schema Shop (SQLSTATE 42501)\n" +
			"HINT: role alice may not use schema Shop. A DBA can open one of its tables with postgres-steward-mcp role --table Shop.<table>, " +
			`which grants USAGE ON SCHEMA "Shop" and SELECT on that table. ` + sent},
		{pg("42501", "permission denied for function f"), "ERROR: permission denied for function f (SQLSTATE 42501)"},
		{&pgconn.PgError{Code: "42501", Message: "permission denied for table t", Hint: "Theirs."},
			"ERROR: permission denied for table t (SQLSTATE 42501)\nHINT: Theirs."},

		{fmt.Errorf("list: %w", &db.ConnectError{Err: pg("28P01", "no")}), connect + "no (SQLSTATE 28P01)\n" +
			"HINT: if this password comes from postgres-steward-mcp setup --request, the DBA may not have created role alice yet"},
		{&db.ConnectError{Err: pg("3D000", "no")}, connect + "no (SQLSTATE 3D000)"},
		{&db.ConnectError{Err: pg("28P01", "no"), PasswordCommand: true}, connect + "no (SQLSTATE 28P01)" + command},
		{&db.ConnectError{Err: pg("28000", "PAM authentication failed"), PasswordCommand: true}, connect + "PAM authentication failed (SQLSTATE 28000)" + command},
		{&db.ConnectError{Err: pg("28000", "no pg_hba.conf entry"), PasswordCommand: true}, connect + "no pg_hba.conf entry (SQLSTATE 28000)"},
		{&db.ConnectError{Err: pg("53300", "too many connections for role")}, connect + "too many connections for role (SQLSTATE 53300)\n" +
			"HINT: each server instance opens up to 5 connections: the CONNECTION LIMIT of role alice must be 5 times the number of instances that share it " +
			`(ALTER ROLE "alice" CONNECTION LIMIT <n>)`},
		{&db.ConnectError{Err: pg("53300", "too many clients")}, connect + "too many clients (SQLSTATE 53300)"}, // max_connections, not the role's limit
	}
	for _, kind := range []string{"table", "view", "materialized view", "foreign table"} {
		cases = append(cases, errorCase{pg("42501", "permission denied for "+kind+" Orders"), "ERROR: permission denied for " + kind + " Orders (SQLSTATE 42501)\n" +
			`HINT: role alice may not read Orders. A DBA can open the whole table with GRANT SELECT ON "Orders" TO "alice" ` +
			"(schema-qualified, with USAGE on its schema; postgres-steward-mcp role --table prints both). " + sent})
	}
	for _, tt := range cases {
		test.Equal(t, Error(tt.err, "alice"), tt.want)
	}
	test.NoErr(t, WithSQL(nil, "SELECT 1"))
}
