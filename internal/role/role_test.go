package role

import (
	"bytes"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

type result struct {
	code        int
	out, errOut string
}

func run(stdin string, args ...string) result {
	var out, errOut bytes.Buffer
	code := Run(args, strings.NewReader(stdin), &out, &errOut)
	return result{code, out.String(), errOut.String()}
}

// scriptFor returns the script printed for args.
func scriptFor(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	r := run(stdin, args...)
	test.Equal(t, r, result{out: r.out}, args)
	return r.out
}

// The lines that name the role, give a right or change data, in one transaction: no password, no table, no right to
// write, nothing for PUBLIC. USAGE goes only to the schemas of the extensions.
func TestObserverScript(t *testing.T) {
	out := scriptFor(t, "")
	lines := regexp.MustCompile("(?m)^(BEGIN;|COMMIT;|.*(steward_observer|GRANT|PASSWORD|INSERT|UPDATE|DELETE|TRUNCATE).*)$").FindAllString(out, -1)
	test.Equal(t, strings.Join(lines, "\n"), `BEGIN;
-- No password here: set it afterwards with \password steward_observer in psql, which keeps it out of the logs.
  IF EXISTS (SELECT FROM pg_roles WHERE rolname = 'steward_observer') THEN
    RAISE NOTICE 'role steward_observer already exists: its attributes and settings are left untouched and it keeps the rights it has; only the grants of this script are applied';
  CREATE ROLE steward_observer LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS
  ALTER ROLE steward_observer SET default_transaction_read_only = on;
  ALTER ROLE steward_observer SET statement_timeout = '30s';
    ALTER ROLE steward_observer SET log_statement = 'all';
    ALTER ROLE steward_observer SET temp_file_limit = '1GB';
DO $$ BEGIN EXECUTE format('GRANT CONNECT ON DATABASE %I TO steward_observer', current_database()); END $$;
  GRANT pg_read_all_stats TO steward_observer;
      EXECUTE format('GRANT USAGE ON SCHEMA %I TO steward_observer', s);
      EXECUTE format('GRANT SELECT ON SEQUENCE %s TO steward_observer', s);
      EXECUTE format('ALTER DEFAULT PRIVILEGES FOR ROLE %I GRANT SELECT ON SEQUENCES TO steward_observer', s);
-- ALTER DEFAULT PRIVILEGES FOR ROLE <owner> GRANT SELECT ON SEQUENCES TO steward_observer;
COMMIT;`)
	const refused = "EXCEPTION WHEN insufficient_privilege THEN\n"
	test.Contains(t, out, "are applied';\n    RETURN;\n  END IF;\n", "NOBYPASSRLS\n    CONNECTION LIMIT 5;\n",
		"\n  BEGIN\n    ALTER ROLE steward_observer SET log_statement = 'all';\n  "+refused+"    RAISE WARNING 'log_statement not set: %;",
		"\n  BEGIN\n    ALTER ROLE steward_observer SET temp_file_limit = '1GB';\n  "+refused+"    RAISE WARNING 'temp_file_limit not set: %;",
		"stats TO steward_observer;\n"+refused+"  RAISE WARNING 'pg_read_all_stats not granted: %;", "WHERE e.extname IN ('pg_stat_statements', 'hypopg') LOOP",
		"CONNECTION LIMIT is 5 times the number of server\n-- instances", "Change 5 below", "-- Defaults a session can change, not protections",
		"column defaults, CHECK\n-- constraints", "-- Remove this block for the strict setting")
}

// Computed by scramVerifier of internal/setup for the password ABCDEFGHIJKLMNOPQRSTUVWXYZ and the salt 0..15.
const (
	salt     = "AAECAwQFBgcICQoLDA0ODw=="
	verifier = "SCRAM-SHA-256$4096:" + salt + "$ivsv+koYh1WYIf3LUN76OJYYrVY3868qvAAiN2KLzp8=:Qd2tMtA2ukDydPiL5Tn0IRqjrQvsMcPCBYemI00P8JY="
)

// The other scripts are the one of a single observer, but for these changes: each role is created on its own, when it
// does not exist, and every grant goes to all of them.
func TestScriptOfTwoRoles(t *testing.T) {
	one := scriptFor(t, "", "--name", "alice")
	create := one[strings.Index(one, "DO $$ BEGIN\n  IF"):strings.Index(one, "\nDO $$ BEGIN EXECUTE")]
	forBob := strings.NewReplacer("alice", "bob", salt, "c2FsdA==")
	tables := []string{"--table", "public.orders", "--table=app.Line Items", "--table", "public.accounts", "--table", "public.orders"}
	want := strings.NewReplacer("Role of", "Roles alice, bob of", "TO alice", "TO alice, bob", create, create+forBob.Replace(create),
		"observer: no right on any table", "observer with 3 table(s) opened", `\password alice`, `\password alice, \password bob`,
		"COMMIT;", `-- Opened tables: the role reads every row and column of these tables, and the tools send
-- what they read to the model provider. explain_query and the index advice work on them.
GRANT USAGE ON SCHEMA "public" TO alice, bob;
GRANT USAGE ON SCHEMA "app" TO alice, bob;
GRANT SELECT ON TABLE "public"."orders" TO alice, bob;
GRANT SELECT ON TABLE "app"."Line Items" TO alice, bob;
GRANT SELECT ON TABLE "public"."accounts" TO alice, bob;

COMMIT;`).Replace(one)
	test.Like(t, scriptFor(t, "", append(tables, "--name", "alice", "--name", "bob")...), want)

	test.Contains(t, scriptFor(t, "", "--table", "app.orders"), "observer with 1 table(s) opened", `GRANT SELECT ON TABLE "app"."orders" TO steward_observer;`)

	created := strings.NewReplacer("LIMIT 5;", "LIMIT 5 PASSWORD '"+verifier+"';", "applied'", "applied. Its password was not changed'").Replace(create)
	want = strings.NewReplacer(create+forBob.Replace(create), created+forBob.Replace(created),
		`-- No password here: set it afterwards with \password alice, \password bob in psql, which keeps it out of the logs.`,
		"-- The PASSWORD of each role is a SCRAM-SHA-256 verifier that the person sent, stored as it is: the\n-- password itself never left their machine.").Replace(want)
	lines := "\n  alice " + verifier + "  \r\n\n\tbob\t\t" + forBob.Replace(verifier) + "\r\n   \n"
	test.Like(t, scriptFor(t, lines, append(tables, "--from", "-")...), want)
	path := t.TempDir() + "/lines"
	test.NoErr(t, os.WriteFile(path, []byte(lines), 0o600))
	test.Like(t, scriptFor(t, "", append([]string{"--from", path}, tables...)...), want, "a file, before the other flags")
}

func TestArgs(t *testing.T) {
	test.Equal(t, run("", "--help"), result{out: Usage})
	_, missing := os.Open("/missing/lines")
	for args, want := range map[string]string{
		"--table orders":                         `invalid value "orders" for flag -table: "orders" is not schema.table`,
		"--table a.b.c":                          `invalid value "a.b.c" for flag -table: "a.b.c" is not schema.table`,
		"--table .b":                             `invalid value ".b" for flag -table: ".b" is not schema.table`,
		"--table a.":                             `invalid value "a." for flag -table: "a." is not schema.table`,
		"--name Bad-Name":                        `--name: "Bad-Name": use lower-case letters, digits and _, starting with a letter or _`,
		"--name a_one --name Bad-Name":           `--name: "Bad-Name": use lower-case letters, digits and _, starting with a letter or _`,
		"--name a_one --name b_two --name a_one": `--name: "a_one" is given twice`,
		"postgres://x":                           `unexpected argument "postgres://x"`,
		"--from - --name bob":                    "--from names the roles: drop --name",
		"--from /missing/lines":                  "--from: " + missing.Error(),
	} {
		test.Equal(t, run("alice "+verifier, strings.Fields(args)...), result{2, "", "error: " + want + "\n"}, args)
	}
}

// The lines come from other people and end in a script that a superuser runs: any line that is not a plain name and
// a well-formed verifier refuses the whole input, and nothing of it reaches the output.
func TestFromRefuses(t *testing.T) {
	const (
		good        = "alice " + verifier + "\n"
		badName     = ": use lower-case letters, digits and _, starting with a letter or _"
		badLine     = "want <role name> <verifier>, separated by a space"
		notVerifier = "line 1: not a SCRAM-SHA-256 verifier: SCRAM-SHA-256$<iterations>:<salt>$<StoredKey>:<ServerKey>"
	)
	body := strings.TrimSuffix(verifier, "=")
	for input, want := range map[string]string{
		good + "bob\n":                              "line 2: " + badLine,
		good + "bob " + verifier + " extra\n":       "line 2: " + badLine,
		"alice " + verifier + "'; DROP ROLE x; --":  "line 1: " + badLine,
		"Alice " + verifier:                         `line 1: "Alice"` + badName,
		"al'ice " + verifier:                        `line 1: "al'ice"` + badName,
		"alice;drop " + verifier:                    `line 1: "alice;drop"` + badName,
		good + "alice " + verifier:                  `line 2: "alice" is given twice`,
		"\n\n \r\n":                                 "no line names a role",
		"":                                          "no line names a role",
		strings.Repeat("x", 70000):                  "bufio.Scanner: token too long",
		"alice " + body + "\n='; DROP ROLE x; --\n": notVerifier, // a line break makes two lines: the second is never read
	} {
		test.Equal(t, run(input, "--from", "-"), result{2, "", "error: --from: " + want + "\n"}, input)
	}
	with := func(old, new string) string { return strings.Replace(verifier, old, new, 1) }
	for _, v := range []string{
		"hunter2",                                                      // a password pasted by mistake: never echoed
		body + "'", body + "';DROP/**/ROLE/**/postgres;--", body + `\`, // ends the literal, or escapes
		body + "$$", verifier + "$$;DROP/**/TABLE/**/x;DO$$", with("4096", "$$"), // ends the DO body
		with("4096", "0"), with("4096", "10000000"), // PostgreSQL runs them all at CREATE ROLE
		// Not base64, padding missing, bits left over, URL-safe: PostgreSQL would hash the text as a password.
		with(salt, ""), with(salt, "A"), with(salt, "abc"), with(salt, "AB=="), with(salt, "AAEC-_QFBgcICQoLDA0ODw=="),
		with("zp8=", "zp9="), with("ivsv+", "ivsv"), // a StoredKey with bits left over, or not of 32 bytes
		with("SCRAM-SHA-256", "md5"), with("SCRAM-SHA-256", "scram-sha-256"),
		with("8JY=", "8J\u00a0="), // a non-ASCII space
		verifier + "x", "x" + verifier,
	} {
		test.Equal(t, run("alice "+v+"\n", "--from", "-"), result{2, "", "error: --from: " + notVerifier + "\n"}, v)
	}
}
