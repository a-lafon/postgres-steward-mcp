//go:build integration

package setup

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/role"
	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testpg"
)

// Lines of the report on the role.
const (
	publicHint   = "; before PostgreSQL 15 every role can create in public, and REVOKE CREATE ON SCHEMA public FROM PUBLIC removes it\n"
	noExtensions = `! pg_stat_statements is not installed: get_top_queries and analyze_workload_indexes will not work (skills pg-index-audit and pg-slow-query lose part of their steps)
! hypopg is not installed: hypothetical indexes and index advice will not work (skills pg-slow-query and pg-index-audit lose part of their steps)
`
)

// terminal runs setup as at a terminal, where the user types input, and pgdba when asked for a password.
func terminal(t *testing.T, input string, args ...string) result {
	t.Helper()
	opts, err := parseArgs(args)
	test.NoErr(t, err)
	var out bytes.Buffer
	s := &session{opts: opts, version: "1.2.3", getenv: os.Getenv, in: bufio.NewReader(strings.NewReader(input)), out: &out,
		interactive: true, readPassword: func() (string, error) { return "pgdba", nil }}
	if err := s.run(context.Background()); err != nil {
		return result{1, out.String(), "error: " + err.Error() + "\n"}
	}
	return result{out: out.String()}
}

// However the password is given, it goes to the pgpass file, and to the configuration of a client only when the user
// asks for it. Each run is compared whole: its output, the commands the clients receive and the files it writes.
func TestSetup(t *testing.T) {
	uri := testpg.Fresh(t)
	u, err := url.Parse(uri)
	test.NoErr(t, err)
	exe, err := os.Executable()
	test.NoErr(t, err)
	version := testpg.Get[string](t, testpg.Conn(t, uri), "SHOW server_version")
	rights := "✓ Role pgdba_ro can only read\n"
	if version < "15" {
		rights = "! Role pgdba_ro can create objects in schema public" + publicHint
	}
	report := "✓ Connected to PostgreSQL " + version + " as pgdba_ro\n" + rights + "✓ Role pgdba_ro reads 0 of 0 tables and views\n" +
		"✓ PostgreSQL will show the server's sessions as " + db.ApplicationName(nil) +
		", after the system account; add ?application_name=<name> to the URI to choose the name\n" + noExtensions
	const (
		clients = "Configure Claude Code and Codex? [Y/n] "
		store   = "Store the password in ~/.pgpass? [Y/n] "
		install = "Install the 4 DBA skills? [Y/n] "
		stored  = "✓ Password stored in ~/.pgpass (readable by you only)\n"
		plain   = "! Codex: the password is in plain text in its configuration\n"
		skills  = ": skills pg-incident, pg-index-audit, pg-migration-review, pg-slow-query in ~/"
		ask     = ", then ask: \"which queries cost the most on this database?\"\n"
	)
	registered := func(client, name string) string {
		return fmt.Sprintf("✓ %s: server %q registered (%s)\n", client, name, exe)
	}
	bare := withPassword(u, "")
	line := fmt.Sprintf("%s:%s:%s:pgdba_ro:pgdba\n", u.Hostname(), u.Port(), u.Path[1:])
	addCodex := "codex mcp add postgres-steward --env DATABASE_URI=" + bare + " -- " + exe + "\n"
	addClaude := fmt.Sprintf(`claude mcp add-json -s user postgres-steward {"args":[],"command":%q,"env":{"DATABASE_URI":%q},"type":"stdio"}`+"\n", exe, bare)
	codex, done := registered("Codex", "postgres-steward"), "✓ Done. Restart Codex"+ask
	codexFiles := map[string]string{"log": addCodex, ".pgpass": line}
	both := registered("Claude Code", "postgres-steward") + "✓ Claude Code" + skills + ".claude/skills\n" +
		codex + "✓ Codex" + skills + ".codex/skills\n✓ Done. Restart Claude Code and Codex" + ask
	bothFiles := map[string]string{"log": addClaude + addCodex, ".pgpass": line}
	maps.Copy(bothFiles, shipped(t, ".claude/skills/", allSkills...))
	maps.Copy(bothFiles, shipped(t, ".codex/skills/", allSkills...))
	for _, tt := range []struct {
		run                func(t *testing.T, input string, args ...string) result
		password, passfile string // PGPASSWORD and PGPASSFILE
		input, args, out   string
		files              map[string]string
	}{
		{run: run, args: uri, out: report + stored + both, files: bothFiles},
		{run: terminal, input: bare + "\n\n\n\n", files: bothFiles,
			out: "Database URI (postgres://user@host:5432/db): Password: " + report + clients + store + install + stored + both},
		{run: terminal, input: "n\n", args: uri, out: report + clients + "Nothing was changed. Pick the clients with --client.\n", files: map[string]string{}},
		{run: terminal, input: "n\nn\n", args: "--client=codex " + uri, out: report + store + install + codex + plain + done,
			files: map[string]string{"log": strings.Replace(addCodex, bare, uri, 1)}},
		{run: run, input: "pgdba\n", args: "--client=codex --no-skills --password-stdin " + bare, out: report + stored + codex + done, files: codexFiles},
		{run: run, args: "--client=codex --no-skills " + bare + "&password=pgdba", out: report + stored + codex + done, files: codexFiles},
		// A client started from a desktop or an IDE does not inherit PGPASSWORD: it is stored like a password given to setup.
		{run: run, password: "pgdba", args: "--client=codex --no-skills " + bare,
			out: "! PGPASSWORD is set: a client started outside this shell will not have it, so it is taken as the password\n" + report + stored + codex + done, files: codexFiles},
		// Nor does it inherit PGPASSFILE: its entry holds the whole path.
		{run: run, passfile: "pass", args: "--client=codex --no-skills " + uri, out: report + strings.Replace(stored, "~/.pgpass", "pass", 1) + codex + done,
			files: map[string]string{"log": strings.Replace(addCodex, " -- ", " --env PGPASSFILE=~/pass -- ", 1), "pass": line}},
		{run: run, passfile: "pass", args: "--client=codex --no-skills --inline --name=prod " + uri, out: report + registered("Codex", "prod") + plain + done,
			files: map[string]string{"log": "codex mcp add prod --env DATABASE_URI=" + uri + " -- " + exe + "\n"}},
	} {
		home := newHome(t, "", "claude", "codex")
		t.Chdir(home)
		t.Setenv("PGPASSWORD", tt.password)
		t.Setenv("PGPASSFILE", tt.passfile)
		test.Equal(t, tt.run(t, tt.input, strings.Fields(tt.args)...), result{out: tt.out}, tt.input, tt.args)
		test.Equal(t, tree(t, home), tt.files, tt.input, tt.args)
	}

	// Without a connection nothing is written, and only a refused password makes setup ask for one.
	home := newHome(t, "", "claude", "codex")
	for _, got := range []result{run(t, "", withPassword(u, "wrong-pass")), terminal(t, "", "postgres://u@127.0.0.1:1/d?sslmode=disable")} {
		test.Match(t, got.errOut, `\Aerror: cannot connect to the database: `)
		test.Lacks(t, got.errOut, "wrong-pass")
		test.Equal(t, got, result{1, "", got.errOut})
	}
	test.Equal(t, tree(t, home), map[string]string{})
}

// What setup says of the rights of a role, where the schema of the tables and of the extensions is closed to PUBLIC.
func TestReport(t *testing.T) {
	for _, name := range []string{"setup_all", "setup_none", "setup_reader"} {
		testpg.Role(t, "", name)
	}
	const closed = "REVOKE ALL ON SCHEMA public FROM PUBLIC"
	empty := testpg.Fresh(t, closed, "GRANT pg_read_all_data TO setup_all", "CREATE SCHEMA app", "GRANT CREATE ON SCHEMA app TO setup_all")
	full := testpg.Fresh(t, closed, "CREATE EXTENSION pg_stat_statements", "CREATE EXTENSION hypopg",
		"CREATE SCHEMA app", "CREATE TABLE t (id int)", "CREATE TABLE u (id int)",
		"GRANT USAGE ON SCHEMA public TO setup_reader, pgdba_rw", "GRANT CREATE ON SCHEMA app, public TO setup_reader",
		"GRANT SELECT ON t TO setup_reader", "GRANT INSERT ON u TO pgdba_rw",
		// As cron.job of pg_cron: a table of an extension, which every role may read.
		"CREATE SCHEMA cronx", "CREATE TABLE cronx.job (command text)",
		"ALTER EXTENSION pg_stat_statements ADD TABLE cronx.job", "GRANT SELECT ON cronx.job TO PUBLIC")
	const (
		onlyReads = "✓ Role ROLE can only read\n"
		uncounted = "! WARNING: role ROLE: pg_stats shows it the column statistics, samples of values included, of 1 extension table(s) that PUBLIC or pg_monitor may read, which the count above and --require-observer leave out: cronx.job\n"
		noStats   = "! Role ROLE does not have pg_read_all_stats: the tools will hide the query texts and session details of other roles\n"
		sessions  = "✓ PostgreSQL will show the server's sessions as postgres-steward-mcp/alice\n"
		hidden    = `! Role ROLE cannot read pg_stat_statements: get_top_queries and analyze_workload_indexes will not work; it needs USAGE on schema public, which the script of postgres-steward-mcp role grants
! Role ROLE cannot use hypopg: hypothetical indexes and index advice will not work; it needs USAGE on schema public, which the script of postgres-steward-mcp role grants
`
	)
	for _, tt := range []struct{ uri, role, want string }{
		{empty, "setup_all", "! Role ROLE can create objects in schema app\n" +
			"! Role ROLE reads 0 of 0 tables and views; it reads every table, those created later too (superuser or pg_read_all_data)\n" +
			"! WARNING: role ROLE: reads every table (pg_read_all_data)\n" + noStats + sessions + noExtensions},
		{full, "setup_none", onlyReads + "✓ Role ROLE reads 0 of <n> tables and views\n" + uncounted + noStats + sessions + hidden},
		{full, "pgdba_ro", onlyReads + "✓ Role ROLE reads 0 of <n> tables and views\n" + uncounted + sessions + hidden},
		{full, "setup_reader", "! Role ROLE can create objects in schema app, public" + publicHint +
			"! Role ROLE reads 1 of <n> tables and views: public.t\n" + uncounted + noStats + sessions},
		{full, "pgdba_rw", "✓ Role ROLE reads 0 of <n> tables and views\n" + uncounted +
			"! WARNING: role ROLE: can write to 1 table(s) or view(s), with its own rights or those of a role it is a member of: public.u; restricted mode refuses writes, but only a role with SELECT only holds for every client\n" + noStats + sessions},
	} {
		r, err := check(context.Background(), testpg.As(tt.uri, tt.role)+"&application_name=alice")
		test.NoErr(t, err)
		var out bytes.Buffer
		(&session{out: &out}).printReport(r)
		_, got, _ := strings.Cut(out.String(), "\n") // after the version, which TestSetup checks
		test.Like(t, got, strings.ReplaceAll(tt.want, "ROLE", tt.role))
	}
}

// Behind a transaction pooler, setup run a second time gets the server connection that the first one used.
func TestCheckTwiceBehindPooler(t *testing.T) {
	for range 2 {
		_, err := check(context.Background(), testpg.Bouncer(t))
		test.NoErr(t, err)
	}
}

// The whole process of a role per person: setup --request on a role that does not exist stores a password and prints a
// line; the DBA runs that line through role --from; the stored password then connects, and setup --request run again
// finds the role working and keeps the password.
func TestRequest(t *testing.T) {
	const name = "steward_request"
	admin := testpg.Conn(t, testpg.Admin(t))
	t.Cleanup(func() { testpg.Exec(t, admin, "DROP ROLE IF EXISTS "+name) })
	uri := testpg.Fresh(t)
	u, err := url.Parse(uri)
	test.NoErr(t, err)
	u.User = url.User(name)
	exe, err := os.Executable()
	test.NoErr(t, err)
	home := newHome(t, "", "claude", "codex")
	request := func(host string) result {
		t.Setenv("PGPASSWORD", "pgdba") // the generated password wins over it
		return run(t, "", "--request", strings.Replace(u.String(), u.Host, host, 1), "--print", "--yes")
	}

	// A database that does not exist cannot be told apart from a role that does not: PostgreSQL checks the password first.
	failed := request("127.0.0.1:1")
	test.Match(t, failed.errOut, `\Aerror: cannot connect to the database: `)
	test.Equal(t, failed, result{1, "", failed.errOut})
	test.Equal(t, tree(t, home), map[string]string{})

	pending := request(u.Host)
	stored := tree(t, home)[".pgpass"]
	test.Match(t, stored, fmt.Sprintf(`\A%s:%s:%s:%s:[A-Z2-7]{26}\n\z`, u.Hostname(), u.Port(), u.Path[1:], name))
	password := stored[len(stored)-27 : len(stored)-1]
	verifier := regexp.MustCompile(`SCRAM-SHA-256\$4096:\S+`).FindString(pending.out)
	test.Equal(t, pending, result{out: `✓ Password stored in ~/.pgpass (readable by you only)
✓ Nothing registered. Add this entry to the MCP configuration of your client:
{
  "mcpServers": {
    "postgres-steward": {
      "command": "` + exe + `",
      "args": [],
      "env": {
        "DATABASE_URI": "` + u.String() + `"
      }
    }
  }
}
✓ Skills: copy each directory of https://github.com/a-lafon/postgres-steward-mcp/tree/v1.2.3/skills into the skills directory of your client, if it reads Agent Skills
Send this line to the DBA, by any channel; the password stays on this machine:
steward_request ` + verifier + `
The DBA pastes it into: postgres-steward-mcp role --from - | psql -v ON_ERROR_STOP=1 -d ` + u.Path[1:] + `
! Role steward_request cannot connect yet: the tools answer with a connection error until the DBA has run it; nothing more is to be done on this machine
`})

	var script bytes.Buffer
	test.Equal(t, role.Run([]string{"--from", "-"}, strings.NewReader(name+" "+verifier+"\n"), &script, io.Discard), 0)
	testpg.Exec(t, testpg.Conn(t, testpg.DSN(testpg.Admin(t), u.Path[1:])), script.String())
	test.Equal(t, testpg.Get[string](t, admin, "SELECT rolpassword FROM pg_authid WHERE rolname = $1", name), verifier)
	again := request(u.Host)
	test.Match(t, again.out, `\A✓ Role steward_request already works with this password: nothing to send to the DBA\n✓ Connected to PostgreSQL `)
	test.Lacks(t, again.out, "SCRAM", password)
	test.Equal(t, again, result{out: again.out})
	test.Equal(t, tree(t, home), map[string]string{".pgpass": stored})

	// ALTER ROLE on a role that exists, the plain SQL way of the README.
	other := rand.Text()
	otherVerifier, err := scramVerifier(other)
	test.NoErr(t, err)
	testpg.Exec(t, admin, "ALTER ROLE "+name+" PASSWORD '"+otherVerifier+"'")
	_, err = check(context.Background(), withPassword(u, other))
	test.NoErr(t, err)
	for _, wrong := range []string{password, otherVerifier} {
		_, err := check(context.Background(), withPassword(u, wrong))
		test.Equal(t, testpg.SQLState(err), "28P01")
	}
}
