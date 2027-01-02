package setup

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgpassfile"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/skills"
)

type result struct {
	code        int
	out, errOut string
}

// run runs setup without a terminal, stdin holding input.
func run(_ *testing.T, input string, args ...string) result {
	var out, errOut bytes.Buffer
	code := Run(context.Background(), args, "1.2.3", os.Getenv, strings.NewReader(input), &out, &errOut)
	return result{code, out.String(), errOut.String()}
}

// newHome makes an empty directory the home directory and returns it, and another one the current directory, so that no
// relative path ends in the repository. The PATH holds only a script for each of the clients, which adds its arguments
// to the file log of the home, then runs body.
func newHome(t *testing.T, body string, clients ...string) string {
	t.Helper()
	if runtime.GOOS == "windows" && len(clients) > 0 {
		t.Skip("shell scripts stand in for the clients")
	}
	home, bin := t.TempDir(), t.TempDir()
	t.Chdir(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // the same on Windows
	t.Setenv("PATH", bin)
	for _, v := range []string{"APPDATA", "PGPASSFILE", "PGPASSWORD", "PGAPPNAME", "PGDATABASE",
		"CLAUDE_CONFIG_DIR", "CODEX_HOME", "COPILOT_HOME", "GEMINI_CLI_HOME"} {
		t.Setenv(v, "")
	}
	for _, c := range clients {
		write(t, filepath.Join(bin, c), fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"%s $*\" >>'%s/log'\n%s\n", c, home, body))
	}
	return home
}

// write writes the file path, that anyone may read and run, and the directories above it.
func write(t *testing.T, path, text string) {
	t.Helper()
	test.NoErr(t, os.MkdirAll(filepath.Dir(path), 0o755))
	test.NoErr(t, os.WriteFile(path, []byte(text), 0o755))
}

// tree returns the text of every file under dir by path, where dir itself is written ~.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	test.NoErr(t, fs.WalkDir(os.DirFS(dir), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		text, err := os.ReadFile(filepath.Join(dir, p))
		files[p] = strings.ReplaceAll(string(text), dir, "~")
		return err
	}))
	return files
}

var allSkills = []string{"pg-incident", "pg-index-audit", "pg-migration-review", "pg-slow-query"}

// shipped returns the files that version 1.2.3 of setup writes in dir for the skills names: all those embedded, and
// the marker.
func shipped(t *testing.T, dir string, names ...string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, name := range names {
		files[dir+name+"/"+marker] = name + " 1.2.3\n"
		embedded, err := fs.Glob(skills.FS, name+"/*")
		test.NoErr(t, err)
		for _, path := range embedded {
			text, err := skills.FS.ReadFile(path)
			test.NoErr(t, err)
			files[dir+path] = string(text)
		}
	}
	return files
}

func TestArgs(t *testing.T) {
	newHome(t, "")
	test.Equal(t, run(t, "", "--help"), result{out: Usage})
	const (
		badURI   = "the database URI must start with postgres:// or postgresql://; for a service name or a keyword string, configure the client by hand (see the README)"
		password = "--request generates the password: remove it from the URI"
	)
	for code, errs := range map[int]map[string]string{1: {
		"":                                       "no database URI: pass it as an argument, for example postgres://user@host:5432/db",
		"mysql://u:hunter2@h/d":                  badURI,
		"postgres://u:hunter2@h:bad/":            badURI,
		"postgres://:hunter2@h/d":                "the database URI names no user: postgres://user@host:5432/db",
		"--request postgres://alice:hunter2@h/d": password,
		"--request postgres://alice@h/d?password=hunter2": password,
		"--request postgres://Alice@h/d":                  `--request: the user of the URI, "Alice", is the role the DBA creates: use lower-case letters, digits and _, starting with a letter or _`,
		"postgres://u:hunter2@h/d?sslmod=x":               `database URI: "sslmod" is not a connection option; the TLS options are sslmode, sslrootcert, sslcert, sslkey and sslpassword, and a misspelled one would leave the server's certificate unchecked`,
	}, 2: {
		"postgres://u@h/d --nope":         "flag provided but not defined: -nope",
		"postgres://u@h/d x --yes":        `unexpected argument "x"`,
		"--client cursor":                 `--client: unknown client "cursor" (valid: claude, codex, copilot, gemini)`,
		"--name a@b":                      `--name: "a@b": use letters, digits, - and _ only`,
		"--print --client codex":          "--print registers nothing: drop --client",
		"--password-stdin --request":      "--request generates the password: drop --password-stdin",
		"--request --inline postgres://h": "--request stores the password in the pgpass file: drop --inline",
	}} {
		for args, want := range errs {
			test.Equal(t, run(t, "", strings.Fields(args)...), result{code, "", "error: " + want + "\n"}, args)
		}
	}
	for args, want := range map[string]options{ // flags may follow the URI
		"postgres://u@h/d --client codex,,gemini --no-skills --name=prod": {
			dsn: "postgres://u@h/d", clients: []*client{findClient("codex"), findClient("gemini")}, noSkills: true, name: "prod"},
		"--request postgres://u@h/d --print --yes": {dsn: "postgres://u@h/d", request: true, print: true, yes: true, name: "postgres-steward"},
		"--inline --password-stdin":                {inline: true, passwordStdin: true, name: "postgres-steward"},
	} {
		o, err := parseArgs(strings.Fields(args))
		test.NoErr(t, err)
		test.Equal(t, o, want, args)
	}
}

func TestURI(t *testing.T) {
	for raw, want := range map[string][3]string{ // the URI without its password, the password, what is printed
		"postgresql://u:p%3Ass@h:5433/d?sslmode=require": {"postgresql://u@h:5433/d?sslmode=require", "p:ss"},
		// The driver lets the password of the query string win.
		"postgres://u:x@h/d?sslmode=require&password=s%26cret&sslpassword=k": {"postgres://u@h/d?sslmode=require&sslpassword=k", "s&cret",
			"! sslpassword stays in the URI, in plain text in the client configuration: setup only moves the password\n"},
	} {
		var out bytes.Buffer
		u, password, err := (&session{opts: options{dsn: raw}, out: &out}).uri()
		test.NoErr(t, err)
		test.Equal(t, [3]string{withPassword(u, ""), password, out.String()}, want, raw)
	}
}

func TestPasswordRefused(t *testing.T) {
	test.Equal(t, passwordRefused(fmt.Errorf("connect: %w", &pgconn.PgError{Code: "28P01"})), true)
	test.Equal(t, passwordRefused(&pgconn.PgError{Code: "28000"}), false)
	test.Equal(t, passwordRefused(errors.New("no such host")), false)
}

func TestWritePgpass(t *testing.T) {
	dir := t.TempDir()
	path, link := filepath.Join(dir, "dotfiles", "pgpass"), filepath.Join(dir, ".pgpass")
	key := [4]string{"db.example.com", "5432", "app", "ro"}
	holds := func(want string) {
		t.Helper()
		test.Equal(t, tree(t, dir), map[string]string{"dotfiles/pgpass": want})
	}
	set := func(path, password string) {
		t.Helper()
		test.NoErr(t, writePgpass(path, key, password))
		file, err := pgpassfile.ReadPassfile(path)
		test.NoErr(t, err)
		test.Equal(t, file.FindPassword(key[0], key[1], key[2], key[3]), password, "read by the driver")
	}
	set(path, "first")
	holds("db.example.com:5432:app:ro:first\n")
	// The driver takes the first line that matches: the new one goes before a wildcard of the user, whose lines all stay.
	const others = "# mine\nother:5432:*:me:keep\n\n#db.example.com:5432:app:ro:old\n*:*:*:ro:any\n"
	write(t, path, others+"db.example.com:5432:app:ro:first\n\n")
	set(path, `n:e\w`)
	holds(`db.example.com:5432:app:ro:n\:e\\w` + "\n" + others)

	const lineBreak = "a pgpass line cannot hold a line break, and the host, database, user or password has one: use --inline"
	test.Equal(t, fmt.Sprint(writePgpass(path, key, "secret\r")), lineBreak)
	test.Equal(t, fmt.Sprint(writePgpass(path, [4]string{"h", "5432", "d", "u\nx"}, "p")), lineBreak)
	test.Err(t, writePgpass(dir, key, "p"), "read ") // what cannot be read is not replaced
	holds(`db.example.com:5432:app:ro:n\:e\\w` + "\n" + others)

	if runtime.GOOS == "windows" {
		t.Skip("a link needs privileges, and a file has no mode")
	}
	test.NoErr(t, os.Symlink(path, link))
	set(link, `\:`)
	holds(`db.example.com:5432:app:ro:\\\:` + "\n" + others) // tree would show a file in place of the link
	file, err := os.Stat(link)
	test.NoErr(t, err)
	test.Equal(t, file.Mode(), 0o600)
}

// Running --request again reuses the password of the pgpass file for the same host, port, database and user, so
// that the verifier sent matches the role a DBA may have created; any other line is left alone.
func TestRequestPassword(t *testing.T) {
	home := newHome(t, "")
	const alice, generated = "postgres://alice@db.example.com:5432/app", "^[A-Z2-7]{26}$"
	password := func(uri string) string {
		t.Helper()
		got, err := (&session{getenv: os.Getenv}).requestPassword(uri)
		test.NoErr(t, err)
		return got
	}
	first := password(alice)
	test.Match(t, first, generated)
	if password(alice) == first {
		t.Error("the same password twice")
	}
	write(t, home+"/.pgpass", "*:*:*:alice:wildcard\n# db.example.com:5432:app:alice:comment\ndb.example.com:5432:app:bob:other\r\n"+
		"db.example.com:5432:app:alice:s\\:ored\r\ndb.example.com:5432:app:alice:second\nlocalhost:5432:app:alice:socket\n"+
		"db.example.com:5432:app:carol:a\\\\b\ndb.example.com:5432::dan:nodb\n")
	for uri, want := range map[string]string{
		alice:                                    "s:ored",
		"postgres://alice@db.example.com/app":    "s:ored", // the default port
		"postgres://alice@/app?host=/tmp":        "socket",
		"postgres://bob@db.example.com:5432/app": "other",
		"postgres://carol@db.example.com/app":    `a\b`,
		"postgres://dan@db.example.com":          "nodb",
	} {
		test.Equal(t, password(uri), want, uri)
	}
	test.Match(t, password("postgres://alice@db.example.com:5433/app"), generated)
	test.Match(t, password("postgres://alice@other.example.com:5432/app"), generated)

	t.Setenv("PGPASSFILE", home) // a file that cannot be read
	_, err := (&session{getenv: os.Getenv}).requestPassword(alice)
	test.Err(t, err, "read ")
}

func TestServerCommand(t *testing.T) {
	exe, err := os.Executable()
	test.NoErr(t, err)
	npx := "npx -y postgres-steward-mcp@0.5.0"
	if runtime.GOOS == "windows" {
		npx = "cmd /c " + npx
	}
	for by, want := range map[[2]string]string{{"npm", "v0.5.0"}: npx, {"npm", "dev"}: exe, {"", "0.5.0"}: exe} { // the launcher and the version
		t.Setenv("POSTGRES_STEWARD_MCP_LAUNCHER", by[0])
		got, err := serverCommand(by[1], os.Getenv)
		test.NoErr(t, err)
		test.Equal(t, strings.Join(got, " "), want, by)
	}
}

func TestPrintEntry(t *testing.T) {
	const plain = "! the password is in plain text in this entry\n"
	for version, ref := range map[string]string{"0.5.0": "v0.5.0", "v0.5.0": "v0.5.0", "dev": "main", "v0.5.1-0.20261201-abcdef": "main"} {
		var out bytes.Buffer
		(&session{opts: options{name: "prod"}, version: version, out: &out}).printEntry(nil, []string{"/bin/pg"}, true, true)
		test.Contains(t, out.String(), `"prod": {`,
			"\n}\n"+plain+"✓ Skills: copy each directory of https://github.com/a-lafon/postgres-steward-mcp/tree/"+ref+"/skills into ")
	}
	var out bytes.Buffer
	(&session{out: &out}).printEntry(nil, []string{"/bin/pg"}, false, false)
	test.Lacks(t, out.String(), plain, "Skills")
}

// Without a database in the URI, PostgreSQL connects to the one named after the role: the command for the DBA names it.
func TestPrintRequest(t *testing.T) {
	newHome(t, "")
	u, err := url.Parse("postgres://alice@h:5432")
	test.NoErr(t, err)
	var out bytes.Buffer
	(&session{out: &out}).printRequest(u, "<verifier>")
	test.Contains(t, out.String(), "\nalice <verifier>\n", " -d alice\n")
}

func findClient(name string) *client {
	return clients[slices.IndexFunc(clients, func(c *client) bool { return c.name == name })]
}

// register registers the command /new -x under the name pg and returns what setup says, or its error.
func register(t *testing.T, client string, env map[string]string) string {
	t.Helper()
	var out bytes.Buffer
	s := &session{opts: options{name: "pg"}, getenv: os.Getenv, out: &out}
	if err := s.register(context.Background(), findClient(client), env, []string{"/new", "-x"}); err != nil {
		return out.String() + err.Error()
	}
	return out.String()
}

func TestRegister(t *testing.T) {
	const (
		geminiOK   = "✓ Gemini CLI: server \"pg\" registered (/new -x)\n"
		geminiCuts = "Gemini CLI: gemini mcp add cuts the value of %s at its first \"=\"; run setup with --print and add the entry to ~/.gemini/settings.json by hand"
	)
	for _, tt := range []struct{ client, uri, pgpass, body, log, want string }{
		// The client may repeat its arguments: the error does not show the password.
		{"codex", "postgres://u:hunter2@h/d", "/p", "echo no: $*; exit 3", "codex mcp add pg --env DATABASE_URI=postgres://u:hunter2@h/d --env PGPASSFILE=/p -- /new -x\n",
			"Codex: codex mcp add failed: exit status 3\nno: mcp add pg --env DATABASE_URI=postgres://u@h/d --env PGPASSFILE=/p -- /new -x"},
		{"claude", "postgres://u:hunter2&@h/d?a=1&b=2", "/p", "echo \"no: $*\"; exit 3",
			`claude mcp add-json -s user pg {"args":["-x"],"command":"/new","env":{"DATABASE_URI":"postgres://u:hunter2\u0026@h/d?a=1\u0026b=2","PGPASSFILE":"/p"},"type":"stdio"}` + "\n",
			"Claude Code: claude mcp add-json failed: exit status 3\n" +
				`no: mcp add-json -s user pg {"args":["-x"],"command":"/new","env":{"DATABASE_URI":"postgres://u@h/d?a=1\u0026b=2","PGPASSFILE":"/p"},"type":"stdio"}`},
		{"gemini", "postgres://u@h/d", "/p", "", "gemini mcp add -s user --env=DATABASE_URI=postgres://u@h/d --env=PGPASSFILE=/p pg /new -- -x\n", geminiOK},
		// gemini would store postgres://u@h/d?sslmode for this URI in the environment: it goes last in the arguments
		// instead, unless it holds a password, and any other value with "=" is refused before gemini runs.
		{"gemini", "postgres://u@h/d?sslmode=require&a=b", "/p", "", "gemini mcp add -s user --env=PGPASSFILE=/p pg /new -- -x postgres://u@h/d?sslmode=require&a=b\n", geminiOK},
		{"gemini", "postgres://h/d?sslmode=require", "/p", "", "gemini mcp add -s user --env=PGPASSFILE=/p pg /new -- -x postgres://h/d?sslmode=require\n", geminiOK},
		{"gemini", "postgres://u:hunter2@h/d?sslmode=require", "/p", "", "", fmt.Sprintf(geminiCuts, "DATABASE_URI")},
		{"gemini", "postgres://u@h/d", "/a=b/pgpass", "", "", fmt.Sprintf(geminiCuts, "PGPASSFILE")},
	} {
		home := newHome(t, tt.body, tt.client)
		test.Equal(t, register(t, tt.client, map[string]string{"DATABASE_URI": tt.uri, "PGPASSFILE": tt.pgpass}), tt.want, tt.uri)
		test.Equal(t, tree(t, home)["log"], tt.log, tt.uri)
	}
}

// Copilot and Claude refuse a name they already have: setup removes the entry of their configuration first, and adds it
// back when the new one is refused, so that a failed run does not leave the user without a server.
func TestRegisterReplacesAnEntry(t *testing.T) {
	const old = `{"type":"local","command":"/old","args":["-o"],"env":{"DATABASE_URI":"postgres://u@h/old"},"tools":["*"]}`
	for _, c := range []struct{ name, label, homeEnv, dir, config, remove, add, addOld string }{
		{"copilot", "Copilot CLI", "COPILOT_HOME", ".copilot", "mcp-config.json", "copilot mcp remove pg\n",
			"copilot mcp add pg --env DATABASE_URI=postgres://u@h/d?a=1&b=2 --env PGPASSFILE=/p -- /new -x\n",
			"copilot mcp add pg --env DATABASE_URI=postgres://u@h/old -- /old -o\n"},
		{"claude", "Claude Code", "CLAUDE_CONFIG_DIR", "", ".claude.json", "claude mcp remove -s user pg\n",
			`claude mcp add-json -s user pg {"args":["-x"],"command":"/new","env":{"DATABASE_URI":"postgres://u@h/d?a=1\u0026b=2","PGPASSFILE":"/p"},"type":"stdio"}` + "\n",
			"claude mcp add-json -s user pg " + old + "\n"},
	} {
		had, added := `{"pg":`+old+`}`, "✓ "+c.label+": server \"pg\" registered (/new -x)\n"
		failed := func(command string) string {
			return strings.Join(strings.Fields(command)[:3], " ") + " failed: exit status 3\nno"
		}
		for _, tt := range []struct{ servers, refuse, log, want string }{ // refuse is a shell pattern of arguments
			{`{}`, "none", c.add, added},
			{had, "none", c.remove + c.add, added},
			{had, "*/new*", c.remove + c.add + c.addOld, c.label + ": " + failed(c.add) + "\nthe previous entry \"pg\" is unchanged"},
			{had, "*add*", c.remove + c.add + c.addOld,
				c.label + ": " + failed(c.add) + "\nthe previous entry \"pg\" was removed and could not be added back: " + failed(c.add)},
			{had, "*remove*", c.remove, c.label + ": " + failed(c.remove)},
		} {
			for _, moved := range []string{"", "moved"} {
				home := newHome(t, `case "$*" in `+tt.refuse+") echo no; exit 3;; esac", c.name)
				t.Chdir(home)
				t.Setenv(c.homeEnv, moved)
				write(t, filepath.Join(cmp.Or(moved, c.dir), c.config), `{"mcpServers":`+tt.servers+`}`)
				env := map[string]string{"DATABASE_URI": "postgres://u@h/d?a=1&b=2", "PGPASSFILE": "/p"}
				test.Equal(t, register(t, c.name, env), tt.want, c.name, tt.refuse, moved)
				test.Equal(t, tree(t, home)["log"], tt.log, c.name, tt.refuse, moved)
			}
		}
	}
}

func TestInstallSkills(t *testing.T) {
	home := newHome(t, "")
	dir, outside := filepath.Join(home, ".codex", "skills"), filepath.Join(home, "outside")
	files := map[string]string{ // of the user, which setup must leave as they are
		"pg-incident/SKILL.md":     "mine",
		"my-skill/SKILL.md":        "mine",
		"my-slow-query/SKILL.md":   "my edits", // a copy: cp -R copies the marker too, which names another directory
		"my-slow-query/" + marker:  "pg-slow-query 1.2.3\n",
		"my-incident/" + oldMarker: "pg-incident 0.4.3\n",
		"pg-index-audit/SKILL.md":  "my edits", // copied back under a shipped name
		"pg-index-audit/" + marker: "my-index-audit 1.2.3\n",
	}
	for path, text := range files {
		write(t, filepath.Join(dir, path), text)
	}
	for path, text := range map[string]string{ // of an earlier version of setup, under the former name of the project too
		"pg-old-name/" + marker:      "pg-old-name 0.5.0\n",
		"pg-older-name/" + oldMarker: "pg-older-name 0.4.0\n",
		"pg-slow-query/SKILL.md":     "from 0.4",
		"pg-slow-query/" + oldMarker: "pg-slow-query 0.4.3\n",
	} {
		write(t, filepath.Join(dir, path), text)
	}
	write(t, filepath.Join(outside, marker), "linked 0.4.0\n")
	if runtime.GOOS != "windows" { // where a link needs privileges
		test.NoErr(t, os.Symlink(outside, filepath.Join(dir, "linked")))
	}
	maps.Copy(files, shipped(t, "", "pg-migration-review", "pg-slow-query"))
	install := func(want string) {
		t.Helper()
		var out bytes.Buffer
		test.NoErr(t, (&session{version: "1.2.3", out: &out, getenv: os.Getenv}).installSkills(findClient("codex")))
		test.Equal(t, out.String(), filepath.FromSlash(want))
		test.Equal(t, tree(t, dir), files)
	}
	const (
		installed = "✓ Codex: skills pg-migration-review, pg-slow-query in ~/.codex/skills\n"
		kept      = "! Codex: kept your own pg-incident, pg-index-audit in ~/.codex/skills: setup did not write it\n"
	)
	install(installed + "✓ Codex: removed pg-old-name, pg-older-name, which this version no longer ships\n" + kept)
	install(installed + kept) // replaces what the first run wrote
	write(t, filepath.Join(dir, "pg-old-name", marker), "pg-old-name 0.5.0\n")
	test.NoErr(t, os.RemoveAll(filepath.Join(dir, "pg-index-audit")))
	maps.Copy(files, shipped(t, "", "pg-index-audit"))
	install("✓ Codex: skills pg-index-audit, pg-migration-review, pg-slow-query in ~/.codex/skills\n" +
		"✓ Codex: removed pg-old-name, which this version no longer ships\n! Codex: kept your own pg-incident in ~/.codex/skills: setup did not write it\n")
	test.Equal(t, tree(t, outside), map[string]string{marker: "linked 0.4.0\n"})
}

func TestSkillsDirectory(t *testing.T) {
	for name, dirs := range map[string][2]string{ // by default, and once its variable names the directory ~/moved
		"claude":  {".claude/skills/", "moved/skills/"},
		"codex":   {".codex/skills/", "moved/skills/"},
		"copilot": {".copilot/skills/", "moved/skills/"},
		"gemini":  {".gemini/skills/", "moved/.gemini/skills/"}, // GEMINI_CLI_HOME stands for ~
	} {
		for i, moved := range []string{"", "/moved"} {
			home, c := newHome(t, ""), findClient(name)
			if moved != "" {
				t.Setenv(c.homeEnv, home+moved)
			}
			test.NoErr(t, (&session{version: "1.2.3", out: io.Discard, getenv: os.Getenv}).installSkills(c))
			test.Equal(t, tree(t, home), shipped(t, dirs[i], allSkills...), name, moved)
		}
	}
}

// Every skill names itself as its directory does, says when to use it, and names only tools the server has.
func TestSkillsAreWellFormed(t *testing.T) {
	tools := []string{"execute_sql", "explain_query", "get_object_details", "list_objects", "list_schemas",
		"get_top_queries", "analyze_db_health", "analyze_query_indexes", "analyze_workload_indexes", "analyze_locks"}
	tool := regexp.MustCompile("^(analyze|get|list)_|_(sql|query)$")
	for _, name := range allSkills {
		text, err := fs.ReadFile(skills.FS, name+"/SKILL.md")
		test.NoErr(t, err)
		test.Match(t, string(text), `\A---\nname: `+name+`\ndescription: .*Use when.*\n---\n`)
		for _, word := range strings.Split(string(text), "`") {
			if tool.MatchString(word) && !slices.Contains(tools, word) {
				t.Errorf("%s names %q, which is not a tool", name, word)
			}
		}
	}
}

func TestLineAndConfirm(t *testing.T) {
	session := func(input string) *session {
		return &session{interactive: true, out: io.Discard, in: bufio.NewReader(strings.NewReader(input))}
	}
	for input, want := range map[string]string{
		"\n": "true <nil>", "": "true <nil>", "Yes\r\n": "true <nil>", "n\n": "false <nil>", "NO": "false <nil>",
		"maybe\n": `false answer y or n, not "maybe"`,
	} {
		test.Equal(t, fmt.Sprint(session(input).confirm("? ")), want, input)
	}
	for input, want := range map[string]string{"secret": "secret<nil>", " s \r\n": " s <nil>", "\n": "<nil>", "": "unexpected end of input"} {
		test.Equal(t, fmt.Sprint(session(input).line("")), want, input)
	}
}

// An interrupt waits for the end of a critical step, unless a second one comes.
func TestInterrupt(t *testing.T) {
	const wait = "\nfinishing the current step; press Ctrl-C again to stop now\n"
	interrupt := func() (chan<- os.Signal, *test.Buffer) {
		sig, out := make(chan os.Signal), &test.Buffer{}
		go onInterrupt(sig, func() { _, _ = fmt.Fprint(out, "restored, ") }, out, func(code int) { _, _ = fmt.Fprint(out, "exit ", code) })
		sig <- os.Interrupt
		return sig, out
	}
	exits := func(out *test.Buffer, before string) {
		t.Helper()
		test.Eventually(t, "the exit", func() bool { return strings.Contains(out.String(), "exit") })
		test.Equal(t, out.String(), before+"restored, interrupted\nexit 130")
	}
	_, out := interrupt()
	exits(out, "")

	// The handler kept the lock, as the process ends there: for the next one, a step is running.
	_, out = interrupt()
	time.Sleep(200 * time.Millisecond)
	test.Equal(t, out.String(), wait)
	critical.Unlock()
	exits(out, wait)

	sig, out := interrupt()
	sig <- os.Interrupt
	exits(out, wait+"stopped during a step: check the entry with the mcp list command of the client, and run setup again\n")
	critical.Unlock()
}

func TestScramVerifier(t *testing.T) {
	salt := []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	got, err := scramVerifierSalt("ABCDEFGHIJKLMNOPQRSTUVWXYZ", salt)
	test.NoErr(t, err)
	// Computed with Python's hashlib.pbkdf2_hmac and hmac, not with this code.
	test.Equal(t, got, "SCRAM-SHA-256$4096:AAECAwQFBgcICQoLDA0ODw==$ivsv+koYh1WYIf3LUN76OJYYrVY3868qvAAiN2KLzp8=:Qd2tMtA2ukDydPiL5Tn0IRqjrQvsMcPCBYemI00P8JY=")
	for password, want := range map[string]string{"": "empty password", "café": "byte 3", "tab\there": "byte 3", "nul\x00": "byte 3", "del\x7f": "byte 3"} {
		_, err := scramVerifierSalt(password, salt)
		test.Err(t, err, want)
	}
	a, err := scramVerifier(" ~") // the first and the last printable characters
	test.NoErr(t, err)
	b, _ := scramVerifier(" ~")
	test.Match(t, a, `^SCRAM-SHA-256\$4096:[A-Za-z0-9+/]{22}==\$`) // a salt of 16 bytes
	if a == b {
		t.Error("the same salt twice")
	}
}
