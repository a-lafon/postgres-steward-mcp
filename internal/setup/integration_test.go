//go:build integration

package setup

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/role"
	"github.com/a-lafon/postgres-steward-mcp/internal/testpg"
)

// fakeClients puts claude and codex scripts on the PATH that append their arguments to <dir>/<cli>.log; like claude
// inside a Claude Code session, they refuse an entry read from standard input. It points HOME, the client homes and PGPASSFILE into the temporary
// directory, and returns it.
func fakeClients(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, cli := range []string{"claude", "codex"} {
		log := filepath.Join(dir, cli+".log")
		script := "#!/bin/sh\necho \"$*\" >> " + log + "\n[ \"$2\" = add-json ] && [ \"$6\" = - ] && exit 1\nexit 0\n"
		if err := os.WriteFile(filepath.Join(dir, cli), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/bin"+string(os.PathListSeparator)+"/usr/bin") // the scripts need cat
	t.Setenv("HOME", dir)
	// In the process environment, not only in setup's: the driver reads PGPASSFILE from there.
	t.Setenv("PGPASSFILE", filepath.Join(dir, "pgpass"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "claude-home"))
	t.Setenv("CODEX_HOME", filepath.Join(dir, "codex-home"))
	return dir
}

func env(string) func(string) string { return os.Getenv }

func readLog(t *testing.T, dir, cli string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, cli+".log"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// split returns the read-only DSN of the fixture without its password, and that password.
func split(t *testing.T) (string, string) {
	t.Helper()
	u, err := url.Parse(testpg.RO(t))
	if err != nil {
		t.Fatal(err)
	}
	pw, _ := u.User.Password()
	return withPassword(u, ""), pw
}

func TestSetupStoresThePasswordInPgpass(t *testing.T) {
	dir := fakeClients(t)
	var out, errOut bytes.Buffer
	code := Run(context.Background(), []string{testpg.RO(t)}, "1.2.3", env(dir), strings.NewReader(""), &out, &errOut)
	if code != 0 {
		t.Fatalf("code %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errOut.String())
	}
	bare, pw := split(t)
	for _, cli := range []string{"claude", "codex"} {
		log := readLog(t, dir, cli)
		if strings.Contains(log, ":"+pw+"@") {
			t.Errorf("%s received the password:\n%s", cli, log)
		}
		pgpass := filepath.Join(dir, "pgpass")
		want := []string{"DATABASE_URI=" + bare + " ", "PGPASSFILE=" + pgpass + " "}
		if cli == "claude" {
			want = []string{`"DATABASE_URI":"` + bare + `"`, `"PGPASSFILE":"` + pgpass + `"`}
		}
		for _, w := range want {
			if !strings.Contains(log, w) {
				t.Errorf("%s did not receive %s:\n%s", cli, w, log)
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "pgpass")); err != nil || !strings.HasSuffix(string(b), ":"+pw+"\n") {
		t.Errorf("pgpass %q %v", b, err)
	}
	for _, home := range []string{"claude-home", "codex-home"} {
		if _, err := os.Stat(filepath.Join(dir, home, "skills", "pg-incident", "SKILL.md")); err != nil {
			t.Error(err)
		}
	}
	for _, want := range []string{"Connected to PostgreSQL", "PostgreSQL will show the server's sessions as " + db.ApplicationName(nil) + ", after the system account", "Password stored in", "Done."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("stdout lacks %q:\n%s", want, out.String())
		}
	}
}

// A client started from a desktop or an IDE does not inherit PGPASSWORD: setup stores it like a password it was
// given, instead of registering an entry that connects only from this shell.
func TestSetupStoresPGPASSWORD(t *testing.T) {
	dir := fakeClients(t)
	bare, pw := split(t)
	t.Setenv("PGPASSWORD", pw)
	var out, errOut bytes.Buffer
	args := []string{"--client=codex", "--no-skills", bare}
	if code := Run(context.Background(), args, "1.2.3", env(dir), strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("code %d\n%s%s", code, out.String(), errOut.String())
	}
	if b, err := os.ReadFile(filepath.Join(dir, "pgpass")); err != nil || !strings.HasSuffix(string(b), ":"+pw+"\n") {
		t.Errorf("pgpass %q %v", b, err)
	}
	if log := readLog(t, dir, "codex"); !strings.Contains(log, "DATABASE_URI="+bare+" ") || strings.Contains(log, ":"+pw+"@") {
		t.Errorf("codex log:\n%s", log)
	}
}

func TestSetupInlineNoSkillsOneClient(t *testing.T) {
	dir := fakeClients(t)
	var out, errOut bytes.Buffer
	args := []string{"--client=codex", "--inline", "--no-skills", "--name", "prod", testpg.RO(t)}
	if code := Run(context.Background(), args, "1.2.3", env(dir), strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("code %d\n%s%s", code, out.String(), errOut.String())
	}
	if log := readLog(t, dir, "codex"); !strings.Contains(log, "mcp add prod --env DATABASE_URI="+testpg.RO(t)+" -- ") || strings.Contains(log, "PGPASSFILE") {
		t.Errorf("codex:\n%s", log)
	}
	if _, err := os.Stat(filepath.Join(dir, "claude.log")); err == nil {
		t.Error("claude was configured")
	}
	if _, err := os.Stat(filepath.Join(dir, "pgpass")); err == nil {
		t.Error("pgpass was written")
	}
	if _, err := os.Stat(filepath.Join(dir, "codex-home", "skills")); err == nil {
		t.Error("skills were installed")
	}
	if !strings.Contains(out.String(), "plain text") {
		t.Errorf("no plain-text warning:\n%s", out.String())
	}
}

func TestSetupPasswordStdin(t *testing.T) {
	dir := fakeClients(t)
	bare, pw := split(t)
	var out, errOut bytes.Buffer
	args := []string{"--client=claude", "--password-stdin", bare}
	if code := Run(context.Background(), args, "1.2.3", env(dir), strings.NewReader(pw+"\n"), &out, &errOut); code != 0 {
		t.Fatalf("code %d\n%s%s", code, out.String(), errOut.String())
	}
	if b, err := os.ReadFile(filepath.Join(dir, "pgpass")); err != nil || !strings.HasSuffix(string(b), ":"+pw+"\n") {
		t.Errorf("pgpass %q %v", b, err)
	}
}

func TestSetupWrongPasswordWritesNothing(t *testing.T) {
	dir := fakeClients(t)
	bare, _ := split(t)
	u, _ := url.Parse(bare)
	var out, errOut bytes.Buffer
	code := Run(context.Background(), []string{withPassword(u, "wrong-pass")}, "1.2.3", env(dir), strings.NewReader(""), &out, &errOut)
	if code != 1 || !strings.Contains(errOut.String(), "cannot connect") {
		t.Errorf("code %d, stderr %q", code, errOut.String())
	}
	if strings.Contains(errOut.String(), "wrong-pass") {
		t.Errorf("the error shows the password: %s", errOut.String())
	}
	for _, f := range []string{"pgpass", "claude.log", "codex.log", "claude-home"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s was written", f)
		}
	}
}

func TestSetupWarnsAboutAWritableRole(t *testing.T) {
	dir := fakeClients(t)
	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"--client=codex", "--no-skills", testpg.RW(t)}, "1.2.3", env(dir), strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("code %d\n%s%s", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "Role pgdba_rw can create objects in schema app_rw") {
		t.Errorf("stdout:\n%s", out.String())
	}
}

// The interactive path: the URI is asked, the password is asked after the bare URI fails, and every
// question takes its default.
func TestSetupInteractive(t *testing.T) {
	dir := fakeClients(t)
	bare, pw := split(t)
	var out bytes.Buffer
	s := &session{
		opts: options{name: defaultName}, version: "1.2.3", getenv: env(dir), out: &out, interactive: true,
		in:           bufio.NewReader(strings.NewReader(bare + "\n\n\n\n")),
		readPassword: func() (string, error) { return pw, nil },
	}
	if err := s.run(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	for _, want := range []string{"Database URI", "Password: ", "Configure Claude Code and Codex? [Y/n]", "Store the password in", "Install the 4 DBA skills? [Y/n]", "Done."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("stdout lacks %q:\n%s", want, out.String())
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "pgpass")); err != nil {
		t.Error(err)
	}
}

// Before PostgreSQL 15 every role may create in schema public: the read-only fixture role is reported for it
// there, and as read-only from 15 on.
func TestSetupReportsTheReadOnlyRole(t *testing.T) {
	r, err := check(context.Background(), testpg.RO(t))
	if err != nil {
		t.Fatal(err)
	}
	if r.canWrite {
		t.Error("pgdba_ro reported as able to write")
	}
	major := 0
	_, _ = fmt.Sscanf(r.version, "%d", &major)
	if want := major < 15; (len(r.createIn) > 0) != want {
		t.Errorf("PostgreSQL %d: createIn %v", major, r.createIn)
	}
	if !r.statements || !r.hypopg {
		t.Errorf("the fixture has both extensions: %+v", r)
	}
}

// bareRole creates a role name that has CONNECT on a new database and nothing else, not even pg_read_all_stats.
// In that database PUBLIC has no USAGE on schema public, which holds pg_stat_statements, and stmts then run as
// postgres. It runs setup for that role and returns its output.
func bareRole(t *testing.T, name string, stmts ...string) string {
	t.Helper()
	ctx := context.Background()
	exec := func(dsn string, stmts ...string) {
		t.Helper()
		c, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close(ctx) }()
		for _, s := range stmts {
			if _, err := c.Exec(ctx, s); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
	}
	t.Cleanup(func() { exec(testpg.Admin(t), "DROP OWNED BY "+name, "DROP ROLE "+name) })
	exec(testpg.Admin(t), "CREATE ROLE "+name+" LOGIN PASSWORD 'pgdba'")
	dbName := testpg.TempDB(t)
	admin := testpg.DSN(testpg.Admin(t), dbName)
	exec(admin, "GRANT CONNECT ON DATABASE "+dbName+" TO "+name,
		"REVOKE USAGE ON SCHEMA public FROM PUBLIC", "CREATE EXTENSION pg_stat_statements")
	exec(admin, stmts...)
	u, err := url.Parse(testpg.DSN(testpg.RO(t), dbName))
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(name, "pgdba")
	dir := fakeClients(t)
	var out, errOut bytes.Buffer
	if code := Run(ctx, []string{"--client=codex", "--no-skills", u.String()}, "1.2.3", env(dir), strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("code %d\n%s%s", code, out.String(), errOut.String())
	}
	return out.String()
}

// Setup says when the role cannot read pg_stat_statements or use hypopg, and stops saying it once the role
// has USAGE on the schema of the extensions.
func TestSetupReportsUnreadablePgStatStatements(t *testing.T) {
	out := bareRole(t, "setup_nousage", "CREATE EXTENSION hypopg")
	for _, want := range []string{
		"! Role setup_nousage cannot read pg_stat_statements: get_top_queries and analyze_workload_indexes will not work; it needs USAGE on schema public, which the script of postgres-steward-mcp role grants\n",
		"! Role setup_nousage cannot use hypopg: hypothetical indexes and index advice will not work; it needs USAGE on schema public, which the script of postgres-steward-mcp role grants\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	if out := bareRole(t, "setup_usage", "CREATE EXTENSION hypopg", "GRANT USAGE ON SCHEMA public TO setup_usage"); strings.Contains(out, "cannot read pg_stat_statements") || strings.Contains(out, "cannot use hypopg") {
		t.Errorf("stdout:\n%s", out)
	}
}

// Setup counts the tables the role reads, so that an observer and a role that reads tables through
// grants are told apart, and says when the role lacks pg_read_all_stats.
func TestSetupReportsWhatTheRoleReads(t *testing.T) {
	out := bareRole(t, "setup_reader", "CREATE TABLE public.t (id int)", "CREATE TABLE public.u (id int)",
		"GRANT USAGE ON SCHEMA public TO setup_reader", "GRANT SELECT ON public.t TO setup_reader")
	for _, want := range []string{
		"! Role setup_reader reads 1 of 2 tables and views: public.t\n",
		"! Role setup_reader does not have pg_read_all_stats: the tools will hide the query texts and session details of other roles\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	out = bareRole(t, "setup_observer", "CREATE TABLE public.t (id int)", "GRANT pg_read_all_stats TO setup_observer")
	if want := "✓ Role setup_observer reads 0 of 1 tables and views\n"; !strings.Contains(out, want) || strings.Contains(out, "pg_read_all_stats") {
		t.Errorf("stdout lacks %q or names pg_read_all_stats:\n%s", want, out)
	}
}

// A role that reads every table gets the read-count line marked even when it counts none, and the line says why.
func TestSetupSaysWhyTheRoleReadsEveryTable(t *testing.T) {
	out := bareRole(t, "setup_readall", "GRANT pg_read_all_data TO setup_readall")
	if want := "! Role setup_readall reads 0 of 0 tables and views; it reads every table, those created later too (superuser or pg_read_all_data)\n"; !strings.Contains(out, want) {
		t.Errorf("stdout lacks %q:\n%s", want, out)
	}
}

// Setup names, as the startup log does, the extension tables left out of the count whose statistics pg_stats shows
// the role: here one every role may read, as pg_cron's cron.job.
func TestSetupReportsUncountedExtensionTables(t *testing.T) {
	out := bareRole(t, "setup_uncounted", "CREATE SCHEMA cronx", "CREATE TABLE cronx.job (command text)",
		"ALTER EXTENSION pg_stat_statements ADD TABLE cronx.job", "GRANT SELECT ON cronx.job TO PUBLIC")
	for _, want := range []string{
		"✓ Role setup_uncounted reads 0 of 0 tables and views\n",
		"! WARNING: role setup_uncounted: pg_stats shows it the column statistics, samples of values included, of 1 extension table(s) that PUBLIC or pg_monitor may read, which the count above and --require-observer leave out: cronx.job\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
}

// The report names the server's sessions as the server will: after the system account, or after the
// application_name of the URI.
func TestSetupReportsTheApplicationName(t *testing.T) {
	t.Setenv("PGAPPNAME", "")
	r, err := check(context.Background(), testpg.RO(t))
	if err != nil {
		t.Fatal(err)
	}
	if r.app != db.ApplicationName(nil) || r.appGiven {
		t.Errorf("app %q given %v, want %q from the system account", r.app, r.appGiven, db.ApplicationName(nil))
	}
	u, err := url.Parse(testpg.RO(t))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("application_name", "alice")
	u.RawQuery = q.Encode()
	if r, err = check(context.Background(), u.String()); err != nil {
		t.Fatal(err)
	}
	if r.app != "postgres-steward-mcp/alice" || !r.appGiven {
		t.Errorf("app %q given %v, want postgres-steward-mcp/alice from the URI", r.app, r.appGiven)
	}
}

// Only a refused password makes setup ask for one: an unreachable host fails at once, without the question.
func TestSetupAsksNoPasswordForANetworkError(t *testing.T) {
	dir := fakeClients(t)
	var out bytes.Buffer
	s := &session{
		opts: options{name: defaultName, dsn: "postgres://u@127.0.0.1:1/d?sslmode=disable"}, version: "1.2.3", getenv: env(dir),
		out: &out, interactive: true, in: bufio.NewReader(strings.NewReader("")),
		readPassword: func() (string, error) { t.Error("the password was asked"); return "", nil },
	}
	if err := s.run(context.Background()); err == nil || !strings.Contains(err.Error(), "cannot connect") {
		t.Errorf("error %v", err)
	}
}

// A password given as ?password= ends up in the pgpass file, not in the client configuration.
func TestSetupMovesTheQueryPassword(t *testing.T) {
	dir := fakeClients(t)
	bare, pw := split(t)
	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"--client=codex", "--no-skills", bare + "&password=" + pw}, "1.2.3", env(dir), strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("code %d\n%s%s", code, out.String(), errOut.String())
	}
	if log := readLog(t, dir, "codex"); strings.Contains(log, "password=") || !strings.Contains(log, "DATABASE_URI="+bare+" ") {
		t.Errorf("codex:\n%s", log)
	}
}

// pgpassLine returns the line of the pgpass file in dir that ends with the password of user, or "".
func pgpassLine(t *testing.T, dir, user string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "pgpass"))
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(b), "\n") {
		if f := pgpassFields(l); len(f) == 5 && f[3] == user {
			return l
		}
	}
	return ""
}

// The whole process of a role per person: setup --request on a role that does not exist stores a password and prints
// a line; the DBA runs that line through role --from; the stored password then connects, and setup --request run
// again finds the role working and keeps the same password.
func TestSetupRequestEndToEnd(t *testing.T) {
	const name = "steward_request"
	ctx := context.Background()
	adminExec := func(dsn string, stmts ...string) {
		t.Helper()
		c, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close(ctx) }()
		for _, s := range stmts {
			if _, err := c.Exec(ctx, s); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
	}
	t.Cleanup(func() { adminExec(testpg.Admin(t), "DROP ROLE IF EXISTS "+name) })
	dbName := testpg.TempDB(t)
	u, err := url.Parse(testpg.DSN(testpg.RO(t), dbName))
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.User(name)
	dir := fakeClients(t)
	t.Setenv("PGPASSWORD", "pgdba") // the generated password wins over it
	request := func() (int, string, string) {
		var out, errOut bytes.Buffer
		code := Run(ctx, []string{"--request", u.String(), "--print", "--yes"}, "1.2.3", env(dir), strings.NewReader(""), &out, &errOut)
		return code, out.String(), errOut.String()
	}

	// A server that does not answer: an error, and nothing written. A database that does not exist cannot be told
	// apart here: PostgreSQL checks the password first, and refuses it for a role that does not exist.
	bad := *u
	bad.Host = "127.0.0.1:1"
	var out, errOut bytes.Buffer
	if code := Run(ctx, []string{"--request", bad.String(), "--print", "--yes"}, "1.2.3", env(dir), strings.NewReader(""), &out, &errOut); code != 1 ||
		!strings.HasPrefix(errOut.String(), "error: cannot connect to the database: ") || out.String() != "" {
		t.Errorf("unreachable server: code %d\n%s%s", code, out.String(), errOut.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "pgpass")); !os.IsNotExist(err) {
		t.Errorf("unreachable server: pgpass file written (%v)", err)
	}

	code, got, stderr := request()
	if code != 0 {
		t.Fatalf("code %d\n%s%s", code, got, stderr)
	}
	stored := pgpassLine(t, dir, name)
	password := pgpassFields(stored)[4]
	if stored == "" || password == "pgdba" || strings.Contains(got+stderr, password) {
		t.Fatalf("pgpass line %q, output:\n%s%s", stored, got, stderr)
	}
	var line string
	for _, l := range strings.Split(got, "\n") {
		if strings.HasPrefix(l, name+" SCRAM-SHA-256$4096:") {
			line = l
		}
	}
	for _, want := range []string{
		"✓ Password stored in " + displayPath(filepath.Join(dir, "pgpass")) + " (readable by you only)\n",
		"✓ Nothing registered. Add this entry to the MCP configuration of your client:\n",
		"\nSend this line to the DBA, by any channel; the password stays on this machine:\n" + line + "\n" +
			"The DBA pastes it into: postgres-steward-mcp role --from - | psql -v ON_ERROR_STOP=1 -d " + dbName + "\n" +
			"! Role " + name + " cannot connect yet: the tools answer with a connection error until the DBA has run it; nothing more is to be done on this machine\n",
	} {
		if line == "" || !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Connected to PostgreSQL") {
		t.Errorf("pending request reported a role:\n%s", got)
	}

	// The DBA's side.
	var script bytes.Buffer
	if code := role.Run([]string{"--from", "-"}, strings.NewReader(line+"\n"), &script, &errOut); code != 0 {
		t.Fatalf("role --from: code %d, %s", code, errOut.String())
	}
	adminExec(testpg.DSN(testpg.Admin(t), dbName), script.String())

	// The client's connection: the URI without a password, the password from the pgpass file.
	if _, err := check(ctx, u.String()); err != nil {
		t.Errorf("connection with the stored password: %v", err)
	}

	code, got, stderr = request()
	if code != 0 || !strings.Contains(got, "✓ Role "+name+" already works with this password: nothing to send to the DBA\n") ||
		!strings.Contains(got, "✓ Connected to PostgreSQL") || strings.Contains(got, "SCRAM") {
		t.Errorf("second run: code %d\n%s%s", code, got, stderr)
	}
	if again := pgpassLine(t, dir, name); again != stored {
		t.Errorf("second run: pgpass line %q, was %q", again, stored)
	}
}
