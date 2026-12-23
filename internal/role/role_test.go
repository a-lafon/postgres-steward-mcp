package role

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func run(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := Run(args, strings.NewReader(""), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestObserverScript(t *testing.T) {
	code, out, errOut := run()
	if code != 0 || errOut != "" {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	for _, want := range []string{
		"BEGIN;\n",
		"\n  IF EXISTS (SELECT FROM pg_roles WHERE rolname = 'steward_observer') THEN\n" +
			"    RAISE NOTICE 'role steward_observer already exists: its attributes and settings are left untouched and it keeps the rights it has; only the grants of this script are applied';\n" +
			"    RETURN;\n  END IF;\n",
		"\n  CREATE ROLE steward_observer LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS\n    CONNECTION LIMIT 5;\n",
		"CONNECTION LIMIT is 5 times the number of server\n-- instances",
		"\\password steward_observer",
		"format('GRANT CONNECT ON DATABASE %I TO steward_observer', current_database())",
		"-- Remove this block for the strict setting",
		"\n  GRANT pg_read_all_stats TO steward_observer;\nEXCEPTION WHEN insufficient_privilege THEN\n  RAISE WARNING 'pg_read_all_stats not granted: %;",
		"-- Defaults a session can change, not protections",
		"\n  ALTER ROLE steward_observer SET default_transaction_read_only = on;\n",
		"\n  ALTER ROLE steward_observer SET statement_timeout = '30s';\n",
		"\n    ALTER ROLE steward_observer SET log_statement = 'all';\n  EXCEPTION WHEN insufficient_privilege THEN\n    RAISE WARNING 'log_statement not set: %;",
		"\n  BEGIN\n    ALTER ROLE steward_observer SET temp_file_limit = '1GB';\n  EXCEPTION WHEN insufficient_privilege THEN\n    RAISE WARNING 'temp_file_limit not set: %;",
		"format('GRANT SELECT ON SEQUENCE %s TO steward_observer', s)",
		"EXCEPTION WHEN insufficient_privilege THEN",
		"ALTER DEFAULT PRIVILEGES FOR ROLE %I GRANT SELECT ON SEQUENCES TO steward_observer",
		"column defaults, CHECK\n-- constraints",
		"WHERE e.extname IN ('pg_stat_statements', 'hypopg') LOOP",
		"format('GRANT USAGE ON SCHEMA %I TO steward_observer', s)",
		"\nCOMMIT;\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("script lacks %q:\n%s", want, out)
		}
	}
	// No password, no table, no write privilege of any kind. USAGE goes only to the schemas of the extensions.
	for _, bad := range []string{"PASSWORD", "ON TABLE", "GRANT USAGE ON SCHEMA \"", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "CREATE ON", "pg_read_all_data", "pg_write"} {
		if strings.Contains(out, bad) {
			t.Errorf("observer script holds %q:\n%s", bad, out)
		}
	}
}

func TestOpenTables(t *testing.T) {
	code, out, _ := run("--name", "agent_ro", "--table", "public.orders", "--table=app.Line Items", "--table", "public.accounts", "--table", "public.orders")
	if code != 0 {
		t.Fatalf("code %d", code)
	}
	want := `-- Opened tables: the role reads every row and column of these tables, and the tools send
-- what they read to the model provider. explain_query and the index advice work on them.
GRANT USAGE ON SCHEMA "public" TO agent_ro;
GRANT USAGE ON SCHEMA "app" TO agent_ro;
GRANT SELECT ON TABLE "public"."orders" TO agent_ro;
GRANT SELECT ON TABLE "app"."Line Items" TO agent_ro;
GRANT SELECT ON TABLE "public"."accounts" TO agent_ro;

COMMIT;
`
	if !strings.HasSuffix(out, want) {
		t.Errorf("script ends with:\n%s\nwant:\n%s", out[strings.LastIndex(out, "-- A role that"):], want)
	}
	if !strings.HasPrefix(out, "-- Role of postgres-steward-mcp, observer with 3 table(s) opened.\n") {
		t.Errorf("header: %q", out[:80])
	}
}

// One script for several names: each role is created on its own, when it does not exist, and every grant goes to
// all of them, the tables opened included.
func TestSeveralNames(t *testing.T) {
	code, out, errOut := run("--name", "a_one", "--table", "app.orders", "--name", "b_two")
	if code != 0 || errOut != "" {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	if strings.Count(out, "BEGIN;\n") != 1 || strings.Count(out, "\nCOMMIT;\n") != 1 {
		t.Errorf("not one transaction:\n%s", out)
	}
	for _, n := range []string{"a_one", "b_two"} {
		for _, want := range []string{
			"rolname = '" + n + "') THEN\n    RAISE NOTICE 'role " + n + " already exists",
			"  CREATE ROLE " + n + " LOGIN",
			"  ALTER ROLE " + n + " SET log_statement = 'all';",
			"  ALTER ROLE " + n + " SET temp_file_limit = '1GB';",
		} {
			if strings.Count(out, want) != 1 {
				t.Errorf("script holds %q %d times, want once:\n%s", want, strings.Count(out, want), out)
			}
		}
	}
	for _, want := range []string{
		"-- Roles a_one, b_two of postgres-steward-mcp, observer with 1 table(s) opened.\n",
		"\\password a_one, \\password b_two in psql",
		"format('GRANT CONNECT ON DATABASE %I TO a_one, b_two', current_database())",
		"\n  GRANT pg_read_all_stats TO a_one, b_two;\n",
		"format('GRANT USAGE ON SCHEMA %I TO a_one, b_two', s)",
		"format('GRANT SELECT ON SEQUENCE %s TO a_one, b_two', s)",
		"GRANT SELECT ON SEQUENCES TO a_one, b_two', s)",
		"GRANT USAGE ON SCHEMA \"app\" TO a_one, b_two;\nGRANT SELECT ON TABLE \"app\".\"orders\" TO a_one, b_two;\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("script lacks %q:\n%s", want, out)
		}
	}
}

func TestArgs(t *testing.T) {
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"--table", "orders"}, `error: invalid value "orders" for flag -table: "orders" is not schema.table` + "\n"},
		{[]string{"--table", "a.b.c"}, `error: invalid value "a.b.c" for flag -table: "a.b.c" is not schema.table` + "\n"},
		{[]string{"--name", "Bad-Name"}, `error: --name: "Bad-Name": use lower-case letters, digits and _, starting with a letter or _` + "\n"},
		{[]string{"--name", "a_one", "--name", "Bad-Name"}, `error: --name: "Bad-Name": use lower-case letters, digits and _, starting with a letter or _` + "\n"},
		{[]string{"--name", "a_one", "--name", "b_two", "--name", "a_one"}, `error: --name: "a_one" is given twice` + "\n"},
		{[]string{"postgres://x"}, `error: unexpected argument "postgres://x"` + "\n"},
	}
	for _, tt := range tests {
		code, out, errOut := run(tt.args...)
		if code != 2 || out != "" || errOut != tt.want {
			t.Errorf("%v: code %d, stdout %q, stderr %q, want %q", tt.args, code, out, errOut, tt.want)
		}
	}
	code, out, _ := run("--help")
	if code != 0 || out != Usage {
		t.Errorf("--help: code %d, stdout %q", code, out)
	}
}

// Computed by scramVerifier of internal/setup for the password ABCDEFGHIJKLMNOPQRSTUVWXYZ and the salt 0..15.
const verifier = "SCRAM-SHA-256$4096:AAECAwQFBgcICQoLDA0ODw==$ivsv+koYh1WYIf3LUN76OJYYrVY3868qvAAiN2KLzp8=:Qd2tMtA2ukDydPiL5Tn0IRqjrQvsMcPCBYemI00P8JY="

func runFrom(input string, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := Run(append([]string{"--from", "-"}, args...), strings.NewReader(input), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestFromVerifiers(t *testing.T) {
	other := strings.Replace(verifier, "AAECAwQFBgcICQoLDA0ODw==", "c2FsdA==", 1)
	code, out, errOut := runFrom("\n  alice "+verifier+"  \r\n\n\tbob\t\t"+other+"\r\n   \n", "--table", "app.orders")
	if code != 0 || errOut != "" {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	for _, want := range []string{
		"-- Roles alice, bob of postgres-steward-mcp, observer with 1 table(s) opened.\n",
		"-- The PASSWORD of each role is a SCRAM-SHA-256 verifier that the person sent, stored as it is: the\n-- password itself never left their machine.\n",
		"\n  CREATE ROLE alice LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS\n    CONNECTION LIMIT 5 PASSWORD '" + verifier + "';\n",
		"\n  CREATE ROLE bob LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS\n    CONNECTION LIMIT 5 PASSWORD '" + other + "';\n",
		"    RAISE NOTICE 'role alice already exists: its attributes and settings are left untouched and it keeps the rights it has; only the grants of this script are applied. Its password was not changed';\n",
		"GRANT SELECT ON TABLE \"app\".\"orders\" TO alice, bob;\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("script lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\\password") {
		t.Errorf("script asks for \\password:\n%s", out)
	}
}

// A file works like standard input, and the --from file is read once the flags are all parsed.
func TestFromFile(t *testing.T) {
	path := t.TempDir() + "/lines"
	if err := os.WriteFile(path, []byte("alice "+verifier+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := run("--from", path)
	if code != 0 || errOut != "" || !strings.Contains(out, "CREATE ROLE alice LOGIN") {
		t.Errorf("code %d, stderr %q, stdout %q", code, errOut, out)
	}
	code, out, errOut = run("--from", path+".missing")
	if code != 2 || out != "" || !strings.HasPrefix(errOut, "error: --from: open "+path+".missing: ") {
		t.Errorf("missing file: code %d, stdout %q, stderr %q", code, out, errOut)
	}
}

// The lines come from other people and end in a script that a superuser runs: any line that is not a plain name and
// a well-formed verifier refuses the whole input, and nothing of it reaches the output.
func TestFromRefuses(t *testing.T) {
	const good = "alice " + verifier + "\n"
	tail := verifier[len(verifier)-1:]
	body := verifier[:len(verifier)-1]
	tests := []struct{ input, want string }{
		{good + "bob\n", "line 2: want <role name> <verifier>, separated by a space"},
		{good + "bob " + verifier + " extra\n", "line 2: want <role name> <verifier>, separated by a space"},
		{"alice " + verifier + "'; DROP ROLE postgres; --", "line 1: want <role name> <verifier>, separated by a space"},
		{"Alice " + verifier, `line 1: "Alice": use lower-case letters, digits and _, starting with a letter or _`},
		{"al'ice " + verifier, `line 1: "al'ice": use lower-case letters, digits and _, starting with a letter or _`},
		{"alice;drop " + verifier, `line 1: "alice;drop": use lower-case letters, digits and _, starting with a letter or _`},
		{good + "alice " + verifier, `line 2: "alice" is given twice`},
		{"\n\n \r\n", "no line names a role"},
		{"", "no line names a role"},
	}
	notVerifier := "line 1: not a SCRAM-SHA-256 verifier: SCRAM-SHA-256$<iterations>:<salt>$<StoredKey>:<ServerKey>"
	for _, v := range []string{
		"hunter2",                              // a password pasted by mistake: never echoed
		body + "'",                             // ends the literal
		body + "';DROP/**/ROLE/**/postgres;--", // and runs SQL
		body + "\\",                            // escapes
		body + "$$",                            // ends the DO body
		body + tail + "$$;DROP/**/TABLE/**/x;DO$$",
		strings.Replace(verifier, "4096", "$$", 1),
		strings.Replace(verifier, "4096", "0", 1),
		strings.Replace(verifier, "4096", "10000000", 1),                 // PostgreSQL runs them all at CREATE ROLE
		strings.Replace(verifier, "AAECAwQFBgcICQoLDA0ODw==", "A", 1),    // not base64: PostgreSQL would hash the text as a password
		strings.Replace(verifier, "AAECAwQFBgcICQoLDA0ODw==", "abc", 1),  // padding missing
		strings.Replace(verifier, "AAECAwQFBgcICQoLDA0ODw==", "AB==", 1), // bits left over
		strings.Replace(verifier, "Lzp8=:", "Lzp9=:", 1),                 // the same in StoredKey
		strings.Replace(verifier, "SCRAM-SHA-256", "md5", 1),
		strings.Replace(verifier, "SCRAM-SHA-256", "scram-sha-256", 1),
		strings.Replace(verifier, "AAECAwQFBgcICQoLDA0ODw==", "", 1),
		strings.Replace(verifier, "AAECAwQFBgcICQoLDA0ODw==", "AAEC-_QFBgcICQoLDA0ODw==", 1), // URL-safe base64
		strings.Replace(verifier, "ivsv+", "ivsv", 1),                                        // StoredKey not 32 bytes
		verifier[:len(verifier)-2] + "\u00a0=",                                               // a non-ASCII space
		verifier + "x",
		"x" + verifier,
	} {
		tests = append(tests, struct{ input, want string }{"alice " + v + "\n", notVerifier})
	}
	for _, tt := range tests {
		code, out, errOut := runFrom(tt.input)
		if want := "error: --from: " + tt.want + "\n"; code != 2 || out != "" || errOut != want {
			t.Errorf("%q: code %d, stdout %q, stderr %q, want %q", tt.input, code, out, errOut, want)
		}
	}
	// A line break inside the verifier makes two lines; the first is refused, the second never read.
	if code, out, _ := runFrom("alice " + body + "\n" + tail + "'; DROP ROLE postgres; --\n"); code != 2 || out != "" {
		t.Errorf("verifier cut by a line break: code %d, stdout %q", code, out)
	}
}

func TestFromArgs(t *testing.T) {
	code, out, errOut := runFrom("alice "+verifier, "--name", "bob")
	if code != 2 || out != "" || errOut != "error: --from names the roles: drop --name\n" {
		t.Errorf("--from with --name: code %d, stdout %q, stderr %q", code, out, errOut)
	}
}
