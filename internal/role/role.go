// Package role is the role subcommand: it prints the SQL script that creates the PostgreSQL role of the server,
// at the observer level or with whole tables opened. It never connects to a database.
package role

import (
	"bufio"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
)

// Usage is printed by role --help.
const Usage = `Usage: postgres-steward-mcp role [flags]

Prints the SQL script that creates the role of the server. It never connects: review the script,
then run it as a superuser, connected to the database the server will use. It can be run again: a
role that already exists keeps its attributes, password and settings, and only receives the grants,
so a table can be opened later to an existing role.

Without --table the role is an observer: it reads no table. It keeps the schema, locks,
slow queries, health and migration review, and loses plans and index advice.

With --from, each line names a role and gives its password as a SCRAM-SHA-256 verifier, which
the person computed on their machine with setup --request:
"<role name> SCRAM-SHA-256$<iterations>:<salt>$<StoredKey>:<ServerKey>".
A role that does not exist is created with it; the password of a role that exists is not changed.

Flags:
  --name    name of the role (default steward_observer); repeatable, one script for every name
  --from    file of lines "<role name> <verifier>", one per person, or - for standard input; replaces --name
  --table   schema.table to open with SELECT on the whole table; repeatable
  -h, --help  print this help and exit
`

const defaultName = "steward_observer"

// validName keeps the role name a plain identifier: it is written unquoted in the script and inside its DO blocks.
var validName = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// ValidName reports whether name can be the name of a role of the script, given to --name or in a line of --from.
func ValidName(name string) bool { return validName.MatchString(name) }

// validVerifier is a SCRAM-SHA-256 verifier as PostgreSQL stores it, keys of 32 bytes. The lines of --from come from
// other people and end inside a literal of a script a superuser runs: this pattern lets through no quote, backslash,
// "$$" or space. At most 7 digits of iterations: PostgreSQL runs them all at CREATE ROLE, about 7 s for 9999999.
var validVerifier = regexp.MustCompile(`^SCRAM-SHA-256\$[1-9][0-9]{0,6}:([A-Za-z0-9+/]+={0,2})\$([A-Za-z0-9+/]{43}=):([A-Za-z0-9+/]{43}=)$`)

// isVerifier reports whether v is a verifier that PostgreSQL stores as it is. One that PostgreSQL cannot parse, a salt
// that is not base64 for instance, is taken for a plain password and hashed: the text sent would then open the role.
func isVerifier(v string) bool {
	m := validVerifier.FindStringSubmatch(v)
	if m == nil {
		return false
	}
	for _, part := range m[1:] {
		if _, err := base64.StdEncoding.Strict().DecodeString(part); err != nil {
			return false
		}
	}
	return true
}

// table is a schema-qualified table name, as the catalog writes it.
type table struct{ schema, name string }

type options struct {
	names     []string
	verifiers map[string]string // by role name, from --from
	tables    []table
}

// Run runs the role subcommand with args (after "role") and returns the exit code. stdin is read by --from -.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	o, err := parseArgs(args, stdin)
	if errors.Is(err, flag.ErrHelp) {
		_, _ = fmt.Fprint(stdout, Usage)
		return 0
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}
	_, _ = fmt.Fprint(stdout, script(o))
	return 0
}

type nameList []string

func (l *nameList) String() string     { return "" }
func (l *nameList) Set(s string) error { *l = append(*l, s); return nil }

type tableList []table

func (l *tableList) String() string { return "" }
func (l *tableList) Set(s string) error {
	schema, name, ok := strings.Cut(s, ".")
	if !ok || schema == "" || name == "" || strings.Contains(name, ".") {
		return fmt.Errorf("%q is not schema.table", s)
	}
	*l = append(*l, table{schema, name})
	return nil
}

func parseArgs(args []string, stdin io.Reader) (options, error) {
	var o options
	fs := flag.NewFlagSet("role", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var names nameList
	var tables tableList
	var from string
	fs.Var(&names, "name", "")
	fs.StringVar(&from, "from", "", "")
	fs.Var(&tables, "table", "")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if fs.NArg() > 0 {
		return o, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	for _, t := range tables {
		if !slices.Contains(o.tables, t) {
			o.tables = append(o.tables, t)
		}
	}
	if from != "" {
		if len(names) > 0 {
			return o, errors.New("--from names the roles: drop --name")
		}
		r := stdin
		if from != "-" {
			f, err := os.Open(from) // #nosec G304 -- the file the user names
			if err != nil {
				return o, fmt.Errorf("--from: %w", err)
			}
			defer func() { _ = f.Close() }()
			r = f
		}
		var err error
		o.names, o.verifiers, err = readVerifiers(r)
		if err != nil {
			return o, fmt.Errorf("--from: %w", err)
		}
		return o, nil
	}
	if len(names) == 0 {
		names = nameList{defaultName}
	}
	for _, n := range names {
		if !validName.MatchString(n) {
			return o, fmt.Errorf("--name: %q: use lower-case letters, digits and _, starting with a letter or _", n)
		}
		if slices.Contains(o.names, n) {
			return o, fmt.Errorf("--name: %q is given twice", n)
		}
		o.names = append(o.names, n)
	}
	return o, nil
}

// readVerifiers reads the lines "<role name> <verifier>" of r, and refuses the whole input at the first line that
// is anything else. Blank lines are skipped.
func readVerifiers(r io.Reader) ([]string, map[string]string, error) {
	var names []string
	verifiers := map[string]string{}
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		f := strings.FieldsFunc(strings.TrimSuffix(sc.Text(), "\r"), func(c rune) bool { return c == ' ' || c == '\t' })
		switch {
		case len(f) == 0:
			continue
		case len(f) != 2:
			return nil, nil, fmt.Errorf("line %d: want <role name> <verifier>, separated by a space", n)
		case !validName.MatchString(f[0]):
			return nil, nil, fmt.Errorf("line %d: %q: use lower-case letters, digits and _, starting with a letter or _", n, f[0])
		// Never quote the value: a password pasted by mistake would end in the terminal.
		case !isVerifier(f[1]):
			return nil, nil, fmt.Errorf("line %d: not a SCRAM-SHA-256 verifier: SCRAM-SHA-256$<iterations>:<salt>$<StoredKey>:<ServerKey>", n)
		case verifiers[f[0]] != "":
			return nil, nil, fmt.Errorf("line %d: %q is given twice", n, f[0])
		}
		names = append(names, f[0])
		verifiers[f[0]] = f[1]
	}
	if err := sc.Err(); err != nil {
		return nil, nil, err
	}
	if len(names) == 0 {
		return nil, nil, errors.New("no line names a role")
	}
	return names, verifiers, nil
}

// script returns the SQL that creates the roles described by o, or applies the grants to those that exist.
// Every statement runs in one transaction.
func script(o options) string {
	r := strings.Join(o.names, ", ") // a GRANT takes a list of roles
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }

	level := "observer: no right on any table"
	if len(o.tables) > 0 {
		level = fmt.Sprintf("observer with %d table(s) opened", len(o.tables))
	}
	if len(o.names) == 1 {
		w("-- Role of postgres-steward-mcp, %s.", level)
	} else {
		w("-- Roles %s of postgres-steward-mcp, %s.", r, level)
	}
	w("-- Generated by postgres-steward-mcp role; nothing was run. Review it, then run it as a superuser,")
	w("-- connected to the database the server will use: psql -v ON_ERROR_STOP=1 -d <database> -f <this file>")
	w("--")
	w("-- The role reads the catalog, as every role does: table and column names, column defaults, CHECK")
	w("-- constraints, view and function definitions, comments and partial-index predicates, which can")
	w("-- hold literal values. It reads no table rows unless a table is opened below.")
	w("")
	w("BEGIN;")
	w("")
	if o.verifiers != nil {
		w("-- The PASSWORD of each role is a SCRAM-SHA-256 verifier that the person sent, stored as it is: the")
		w("-- password itself never left their machine.")
	} else {
		var pw []string
		for _, n := range o.names {
			pw = append(pw, "\\password "+n)
		}
		w("-- No password here: set it afterwards with %s in psql, which keeps it out of the logs.", strings.Join(pw, ", "))
	}
	w("-- The server holds up to %d connections: CONNECTION LIMIT is %d times the number of server", db.MaxConns, db.MaxConns)
	w("-- instances that share this role. Change %d below if several instances use it.", db.MaxConns)
	w("--")
	w("-- Defaults a session can change, not protections: the role holds no write privilege anyway.")
	w("--")
	w("-- Statement log: PostgreSQL writes every statement of this role to its log, whether it comes from the")
	w("-- server or from any other client. The server starts each transaction with a statement that holds its")
	w("-- application_name, which says who runs it. A session cannot switch this log off: only a superuser sets")
	w("-- log_statement. The log then holds the statements whole, values included. Remove the log_statement")
	w("-- lines to log nothing more. Run by a role that may not set log_statement, it is skipped with a WARNING.")
	w("--")
	w("-- Temporary files: temp_file_limit stops a query whose temporary files, those of a big sort or hash, take")
	w("-- more than 1 GB of disk. The limit is per process: each session and each parallel worker has its own. A")
	w("-- session cannot raise it: only a superuser sets temp_file_limit. Change 1GB below, or remove these lines")
	w("-- to keep the limit of the server. Run by a role that may not set it, it is skipped with a WARNING.")
	w("--")
	w("-- A role that already exists is left as it is: its attributes, password and settings are not changed,")
	w("-- and it keeps every right it already has. It only receives the grants that follow.")
	for _, n := range o.names {
		notice, password := "", ""
		if v := o.verifiers[n]; v != "" {
			// v matches validVerifier: it holds no quote and no "$$", and ends neither the literal nor the DO body.
			notice = ". Its password was not changed"
			password = fmt.Sprintf(" PASSWORD '%s'", v)
		}
		w("DO $$ BEGIN")
		w("  IF EXISTS (SELECT FROM pg_roles WHERE rolname = '%s') THEN", n)
		w("    RAISE NOTICE 'role %s already exists: its attributes and settings are left untouched and it keeps the rights it has; only the grants of this script are applied%s';", n, notice)
		w("    RETURN;")
		w("  END IF;")
		w("  CREATE ROLE %s LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS", n)
		w("    CONNECTION LIMIT %d%s;", db.MaxConns, password)
		w("  ALTER ROLE %s SET default_transaction_read_only = on;", n)
		w("  ALTER ROLE %s SET statement_timeout = '30s';", n)
		w("  BEGIN")
		w("    ALTER ROLE %s SET log_statement = 'all';", n)
		w("  EXCEPTION WHEN insufficient_privilege THEN")
		w("    RAISE WARNING 'log_statement not set: %%; the statements of this role will not be logged', SQLERRM;")
		w("  END;")
		w("  BEGIN")
		w("    ALTER ROLE %s SET temp_file_limit = '1GB';", n)
		w("  EXCEPTION WHEN insufficient_privilege THEN")
		w("    RAISE WARNING 'temp_file_limit not set: %%; the temporary files of this role keep the limit of the server', SQLERRM;")
		w("  END;")
		w("END $$;")
	}
	w("")
	w("DO $$ BEGIN EXECUTE format('GRANT CONNECT ON DATABASE %%I TO %s', current_database()); END $$;", r)
	w("")
	w("-- Query texts and session details of other roles (pg_stat_statements, pg_stat_activity).")
	w("-- Remove this block for the strict setting: PostgreSQL then hides the query texts and session")
	w("-- details of other roles, and slow-query analysis is lost. Run by a role without ADMIN OPTION on")
	w("-- pg_read_all_stats (PostgreSQL 16 and later), the grant is skipped with a WARNING.")
	w("DO $$ BEGIN")
	w("  GRANT pg_read_all_stats TO %s;", r)
	w("EXCEPTION WHEN insufficient_privilege THEN")
	w("  RAISE WARNING 'pg_read_all_stats not granted: %%; the tools will hide the query texts and session details of other roles', SQLERRM;")
	w("END $$;")
	w("")
	w("-- Schemas of pg_stat_statements and hypopg, when they are installed: without USAGE on the schema, the")
	w("-- slow queries and the hypothetical indexes fail when PUBLIC has no USAGE on it. USAGE also lets the role")
	w("-- call the functions of that schema; the startup log warns about the SECURITY DEFINER ones. Run by a role")
	w("-- that may not grant it, a grant is skipped with a WARNING that names the schema.")
	w("DO $$")
	w("DECLARE s text;")
	w("BEGIN")
	w("  FOR s IN SELECT DISTINCT n.nspname FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace")
	w("           WHERE e.extname IN ('pg_stat_statements', 'hypopg') LOOP")
	w("    BEGIN")
	w("      EXECUTE format('GRANT USAGE ON SCHEMA %%I TO %s', s);", r)
	w("    EXCEPTION WHEN insufficient_privilege THEN")
	w("      RAISE WARNING 'USAGE on schema %% not granted: %%; get_top_queries or the hypothetical indexes may fail', s, SQLERRM;")
	w("    END;")
	w("  END LOOP;")
	w("END $$;")
	w("")
	w("-- Sequences: SELECT lets the sequence check read last_value. A sequence is a counter, not rows.")
	w("-- Remove this block to leave the sequences unchecked. Run without superuser (a managed service),")
	w("-- a grant the running role may not give is skipped with a NOTICE that names it.")
	w("DO $$")
	w("DECLARE s text;")
	w("BEGIN")
	w("  FOR s IN SELECT format('%%I.%%I', n.nspname, c.relname) FROM pg_class c")
	w("           JOIN pg_namespace n ON n.oid = c.relnamespace")
	w("           WHERE c.relkind = 'S' AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema' LOOP")
	w("    BEGIN")
	w("      EXECUTE format('GRANT SELECT ON SEQUENCE %%s TO %s', s);", r)
	w("    EXCEPTION WHEN insufficient_privilege THEN")
	w("      RAISE NOTICE 'sequence %% left unchecked: %%', s, SQLERRM;")
	w("    END;")
	w("  END LOOP;")
	w("  -- Sequences created later by the roles that own tables or sequences today.")
	w("  FOR s IN SELECT DISTINCT pg_get_userbyid(c.relowner) FROM pg_class c")
	w("           JOIN pg_namespace n ON n.oid = c.relnamespace")
	w("           WHERE c.relkind IN ('r', 'p', 'S')")
	w("             AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema' LOOP")
	w("    BEGIN")
	w("      EXECUTE format('ALTER DEFAULT PRIVILEGES FOR ROLE %%I GRANT SELECT ON SEQUENCES TO %s', s);", r)
	w("    EXCEPTION WHEN insufficient_privilege THEN")
	w("      RAISE NOTICE 'sequences that %% creates later left unchecked: %%', s, SQLERRM;")
	w("    END;")
	w("  END LOOP;")
	w("END $$;")
	w("-- A role that starts creating tables later needs its own line:")
	w("-- ALTER DEFAULT PRIVILEGES FOR ROLE <owner> GRANT SELECT ON SEQUENCES TO %s;", r)
	w("")
	if len(o.tables) > 0 {
		w("-- Opened tables: the role reads every row and column of these tables, and the tools send")
		w("-- what they read to the model provider. explain_query and the index advice work on them.")
		var schemas []string
		for _, t := range o.tables {
			if !slices.Contains(schemas, t.schema) {
				schemas = append(schemas, t.schema)
				w("GRANT USAGE ON SCHEMA %s TO %s;", pgx.Identifier{t.schema}.Sanitize(), r)
			}
		}
		for _, t := range o.tables {
			w("GRANT SELECT ON TABLE %s TO %s;", pgx.Identifier{t.schema, t.name}.Sanitize(), r)
		}
		w("")
	}
	w("COMMIT;")
	return b.String()
}
