// Package setup is the setup subcommand: it checks a database URI, keeps its password out of the client
// configuration (in the pgpass file by default), registers the server with the AI clients found on the PATH and
// installs the agent skills next to it.
package setup

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/term"

	"github.com/a-lafon/postgres-steward-mcp/internal/config"
	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/role"
)

// Usage is printed by setup --help.
const Usage = `Usage: postgres-steward-mcp setup [flags] [DATABASE_URI]

Checks the database URI, stores its password in the pgpass file, registers the server
with the AI clients found on the PATH (Claude Code, Codex, Copilot CLI,
Gemini CLI) and installs the DBA skills.
Asks for what is missing; run it again to update the server version and the skills.

With --request, for a role the DBA has not created yet: setup generates the password, stores it,
configures the clients, and prints one line, the role name and the SCRAM-SHA-256 verifier of the
password, to send to the DBA, who creates the role with postgres-steward-mcp role --from. The
password never leaves this machine.

Flags:
  --client          comma list of clients to configure: claude, codex, copilot, gemini (default: every one found)
  --name            name of the server entry (default postgres-steward)
  --request         for a role the DBA has not created yet: generate its password and print the line to send to the DBA
  --password-stdin  read the password from standard input
  --inline          keep the password in the client configuration instead of the pgpass file
  --no-skills       register the server only, without the skills
  --print           register nothing: print the server entry to add to any other client
  --yes             accept every default without asking
  -h, --help        print this help and exit
`

var validName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// critical is held while setup changes a file or a client entry in several steps; Ctrl-C waits for it.
var critical sync.Mutex

// options are the flags and argument of the setup subcommand.
type options struct {
	clients       []*client
	name          string
	dsn           string
	request       bool // setup generates the password and prints the line to send to the DBA
	passwordStdin bool
	inline        bool
	noSkills      bool
	print         bool
	yes           bool
}

// session holds the input and output of one run; tests replace interactive and readPassword.
type session struct {
	opts         options
	version      string
	getenv       func(string) string
	in           *bufio.Reader
	out          io.Writer
	interactive  bool
	readPassword func() (string, error)
}

// Run runs the setup subcommand with args (after "setup") and returns the exit code.
func Run(ctx context.Context, args []string, version string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	opts, err := parseArgs(args)
	if errors.Is(err, flag.ErrHelp) {
		_, _ = fmt.Fprint(stdout, Usage)
		return 0
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}
	s := &session{opts: opts, version: version, getenv: getenv, in: bufio.NewReader(stdin), out: stdout}
	restore := func() {}
	if f, ok := stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		s.interactive = true
		s.readPassword = func() (string, error) {
			b, err := term.ReadPassword(int(f.Fd()))
			_, _ = fmt.Fprintln(stdout)
			return string(b), err
		}
		if st, err := term.GetState(int(f.Fd())); err == nil {
			restore = func() { _ = term.Restore(int(f.Fd()), st) }
		}
	}
	// A read from the terminal does not end when ctx is canceled: Ctrl-C has to stop the process itself, after
	// turning the echo back on if it came during the password.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sig)
	go onInterrupt(sig, restore, stderr, os.Exit)
	if err := s.run(ctx); err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

// onInterrupt waits for a first signal, then exits with code 130 after turning the terminal back. During a critical
// step it waits for the step to end, so that an entry is never left removed and not yet replaced, nor a file half
// written; a second signal stops at once, for a client command that would hang.
func onInterrupt(sig <-chan os.Signal, restore func(), stderr io.Writer, exit func(int)) {
	<-sig
	if !critical.TryLock() {
		_, _ = fmt.Fprintln(stderr, "\nfinishing the current step; press Ctrl-C again to stop now")
	wait:
		for !critical.TryLock() {
			select {
			case <-sig:
				_, _ = fmt.Fprintln(stderr, "stopped during a step: check the entry with the mcp list command of the client, and run setup again")
				break wait
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	restore()
	_, _ = fmt.Fprintln(stderr, "interrupted")
	exit(130)
}

func parseArgs(args []string) (options, error) {
	var o options
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var names string
	fs.StringVar(&names, "client", "", "")
	fs.BoolVar(&o.request, "request", false, "")
	fs.StringVar(&o.name, "name", "postgres-steward", "")
	fs.BoolVar(&o.passwordStdin, "password-stdin", false, "")
	fs.BoolVar(&o.inline, "inline", false, "")
	fs.BoolVar(&o.noSkills, "no-skills", false, "")
	fs.BoolVar(&o.print, "print", false, "")
	fs.BoolVar(&o.yes, "yes", false, "")
	// The flag package stops at the first argument: parse again after it, so flags may follow the URI.
	var positional []string
	err := fs.Parse(args)
	for err == nil && fs.NArg() > 0 {
		positional = append(positional, fs.Arg(0))
		err = fs.Parse(fs.Args()[1:])
	}
	switch {
	case err != nil:
		return o, err
	case len(positional) > 1:
		return o, fmt.Errorf("unexpected argument %q", positional[1])
	case o.request && o.passwordStdin:
		return o, errors.New("--request generates the password: drop --password-stdin")
	case o.request && o.inline:
		return o, errors.New("--request stores the password in the pgpass file: drop --inline")
	case !validName.MatchString(o.name):
		return o, fmt.Errorf("--name: %q: use letters, digits, - and _ only", o.name)
	}
	if len(positional) == 1 {
		o.dsn = positional[0]
	}
	for _, name := range strings.Split(names, ",") {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		i := slices.IndexFunc(clients, func(c *client) bool { return c.name == name })
		if i < 0 {
			return o, fmt.Errorf("--client: unknown client %q (valid: %s)", name, clientNames())
		}
		o.clients = append(o.clients, clients[i])
	}
	if o.print && len(o.clients) > 0 {
		return o, errors.New("--print registers nothing: drop --client")
	}
	return o, nil
}

func (s *session) run(ctx context.Context) error {
	// Everything is asked and checked first: nothing is written until the database answered.
	u, password, err := s.uri()
	if err != nil {
		return err
	}
	user, bare := u.User.Username(), withPassword(u, "")
	if s.opts.request && password != "" {
		return errors.New("--request generates the password: remove it from the URI")
	}
	if s.opts.request && !role.ValidName(user) {
		return fmt.Errorf("--request: the user of the URI, %q, is the role the DBA creates: use lower-case letters, digits and _, starting with a letter or _", user)
	}
	if err := validate(bare); err != nil {
		return err
	}
	// A client started from a desktop or an IDE does not inherit PGPASSWORD: it is taken as the password given, so it
	// is stored or inlined, and kept from the driver, so that the checks test what the client will have.
	if p := s.getenv("PGPASSWORD"); p != "" {
		if password == "" && !s.opts.passwordStdin && !s.opts.request {
			password = p
			s.say("!", "PGPASSWORD is set: a client started outside this shell will not have it, so it is taken as the password")
		}
		if err := os.Unsetenv("PGPASSWORD"); err != nil {
			return err
		}
	}
	if s.opts.passwordStdin {
		if password, err = s.line(""); err != nil {
			return fmt.Errorf("read the password from standard input: %w", err)
		}
	}
	if s.opts.request {
		if password, err = s.requestPassword(bare); err != nil {
			return err
		}
	}
	rep, err := check(ctx, withPassword(u, password))
	var verifier string // of the password of a role that the DBA has not created yet
	switch {
	case s.opts.request && err == nil:
		s.say("✓", "Role %s already works with this password: nothing to send to the DBA", user)
	case s.opts.request && passwordRefused(err): // the server says 28P01 for a role that does not exist too
		if verifier, err = scramVerifier(password); err != nil {
			return fmt.Errorf("the password of %s in %s cannot be sent as a verifier (%w): remove its line to generate a new one", user, displayPath(pgpassPath(s.getenv)), err)
		}
	case password == "" && s.interactive && passwordRefused(err):
		// Without a password, only the pgpass file or the server's trust rules could have provided one.
		_, _ = fmt.Fprint(s.out, "Password: ")
		if password, err = s.readPassword(); err != nil {
			return err
		}
		rep, err = check(ctx, withPassword(u, password))
	}
	if err != nil {
		return err
	}
	if verifier == "" {
		s.printReport(rep)
	}

	var picked []*client
	if !s.opts.print {
		if picked, err = s.pickClients(); err != nil || picked == nil {
			return err
		}
	}
	inline := s.opts.inline
	if password != "" && !inline && !s.opts.request {
		ok, err := s.confirm(fmt.Sprintf("Store the password in %s? [Y/n] ", displayPath(pgpassPath(s.getenv))))
		if err != nil {
			return err
		}
		inline = !ok
	}
	skills := !s.opts.noSkills
	if skills && !s.opts.print {
		if skills, err = s.confirm(fmt.Sprintf("Install the %d DBA skills? [Y/n] ", len(skillNames))); err != nil {
			return err
		}
	}

	env := map[string]string{"DATABASE_URI": bare}
	if password != "" && inline {
		env["DATABASE_URI"] = withPassword(u, password)
	} else if password != "" {
		if err := s.storePassword(ctx, bare, password, verifier != ""); err != nil {
			return err
		}
	}
	if p := s.getenv("PGPASSFILE"); p != "" && !inline {
		// A client started from a desktop or an IDE does not inherit the variable, and would read ~/.pgpass.
		if env["PGPASSFILE"], err = filepath.Abs(p); err != nil {
			return err
		}
	}
	command, err := serverCommand(s.version, s.getenv)
	if err != nil {
		return err
	}
	if s.opts.print {
		s.printEntry(env, command, inline && password != "", skills)
		s.printRequest(u, verifier)
		return nil
	}
	var labels []string
	for _, c := range picked {
		if err := s.register(ctx, c, env, bare, command); err != nil {
			return err
		}
		if inline && password != "" {
			s.say("!", "%s: the password is in plain text in its configuration", c.label)
		}
		if skills {
			if err := s.installSkills(c); err != nil {
				return err
			}
		}
		labels = append(labels, c.label)
	}
	question := ", then ask: \"which queries cost the most on this database?\""
	if verifier != "" { // it would only get a connection error
		question = ""
	}
	s.say("✓", "Done. Restart %s%s", strings.Join(labels, " and "), question)
	s.printRequest(u, verifier)
	return nil
}

// requestPassword returns the password of --request: the one the pgpass file holds for bare, so that running setup
// again sends a verifier of the same password and never breaks a role the DBA created, or a new one.
func (s *session) requestPassword(bare string) (string, error) {
	key, err := pgpassKey(bare)
	if err != nil {
		return "", err
	}
	password, _, err := readPgpass(pgpassPath(s.getenv), key)
	if err != nil {
		return "", err
	}
	if password == nil {
		return rand.Text(), nil // 26 base32 characters, 128 random bits
	}
	return *password, nil
}

// printRequest prints, for a pending --request, the line to send to the DBA and what the DBA runs. It prints
// nothing when verifier is empty.
func (s *session) printRequest(u *url.URL, verifier string) {
	if verifier == "" {
		return
	}
	s.say("", "Send this line to the DBA, by any channel; the password stays on this machine:")
	s.say("", "%s %s", u.User.Username(), verifier)
	key, _ := pgpassKey(withPassword(u, "")) // parsed without error before
	// Without a database in the URI, PostgreSQL connects to the one named after the role.
	s.say("", "The DBA pastes it into: postgres-steward-mcp role --from - | psql -v ON_ERROR_STOP=1 -d %s", cmp.Or(key[2], u.User.Username()))
	s.say("!", "Role %s cannot connect yet: the tools answer with a connection error until the DBA has run it; nothing more is to be done on this machine", u.User.Username())
}

// server is an entry of the configuration as most clients write it; a struct keeps command first in the output.
type server struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
}

// printEntry prints the server entry in the mcpServers form most clients read, and where the skills are.
func (s *session) printEntry(env map[string]string, command []string, plainPassword, skills bool) {
	servers := map[string]server{s.opts.name: {command[0], command[1:], env}}
	entry, _ := json.MarshalIndent(map[string]any{"mcpServers": servers}, "", "  ") // strings always marshal
	s.say("✓", "Nothing registered. Add this entry to the MCP configuration of your client:")
	_, _ = fmt.Fprintln(s.out, string(entry))
	if plainPassword {
		s.say("!", "the password is in plain text in this entry")
	}
	if skills {
		ref := "v" + strings.TrimPrefix(s.version, "v")
		if s.version == "dev" || strings.Contains(s.version, "-") { // a pseudo-version or a pre-release: use the default branch
			ref = "main"
		}
		s.say("✓", "Skills: copy each directory of https://github.com/a-lafon/postgres-steward-mcp/tree/%s/skills into the skills directory of your client, if it reads Agent Skills", ref)
	}
}

// uri returns the database URI without its password, and that password. It asks for the URI when no argument
// gave it.
func (s *session) uri() (*url.URL, string, error) {
	raw := s.opts.dsn
	if raw == "" {
		if !s.interactive {
			return nil, "", errors.New("no database URI: pass it as an argument, for example postgres://user@host:5432/db")
		}
		_, _ = fmt.Fprint(s.out, "Database URI (postgres://user@host:5432/db): ")
		var err error
		if raw, err = s.line(""); err != nil {
			return nil, "", err
		}
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		// The error of url.Parse quotes the input, password included: never print it.
		return nil, "", errors.New("the database URI must start with postgres:// or postgresql://; for a service name or a keyword string, configure the client by hand (see the README)")
	}
	if u.User == nil || u.User.Username() == "" {
		return nil, "", errors.New("the database URI names no user: postgres://user@host:5432/db")
	}
	password, _ := u.User.Password()
	// The driver also reads a password from the query string, where it wins over the user info: move it out, so
	// that it is stored like the other one instead of staying in the client configuration.
	if q := u.Query(); q.Has("password") {
		password = q.Get("password")
		q.Del("password")
		u.RawQuery = q.Encode()
	}
	if u.Query().Has("sslpassword") {
		s.say("!", "sslpassword stays in the URI, in plain text in the client configuration: setup only moves the password")
	}
	return u, password, nil
}

// passwordRefused reports whether err is the server refusing the password (SQLSTATE 28P01), the one connection
// error that typing a password can fix.
func passwordRefused(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "28P01"
}

// withPassword returns u as a string with password, or without any password when it is empty.
func withPassword(u *url.URL, password string) string {
	c := *u
	c.User = url.User(u.User.Username())
	if password != "" {
		c.User = url.UserPassword(u.User.Username(), password)
	}
	return c.String()
}

// validate checks the URI the way the server will at startup, so that a refused option fails here.
func validate(dsn string) error {
	cfg, err := config.Parse([]string{dsn}, func(string) string { return "" })
	if err != nil {
		return err
	}
	d, err := db.New(cfg) // parses the connection options; opens no connection
	if err != nil {
		return err
	}
	d.Close()
	return nil
}

// pickClients returns the clients to configure, or nil when the user declines.
func (s *session) pickClients() ([]*client, error) {
	for _, c := range s.opts.clients {
		if !c.installed() {
			return nil, fmt.Errorf("%s: the %s command is not on the PATH", c.label, c.name)
		}
	}
	if len(s.opts.clients) > 0 {
		return s.opts.clients, nil
	}
	var found []*client
	var labels []string
	for _, c := range clients {
		if c.installed() {
			found = append(found, c)
			labels = append(labels, c.label)
		}
	}
	if len(found) == 0 {
		return nil, fmt.Errorf("found none of %s on the PATH; for another client, run setup with --print and add the entry it prints", clientNames())
	}
	ok, err := s.confirm(fmt.Sprintf("Configure %s? [Y/n] ", strings.Join(labels, " and ")))
	if err == nil && !ok {
		s.say("", "Nothing was changed. Pick the clients with --client.")
		return nil, nil
	}
	return found, err
}

// confirm asks a yes/no question whose default is yes. Without a terminal, or with --yes, it answers yes.
func (s *session) confirm(question string) (bool, error) {
	if !s.interactive || s.opts.yes {
		return true, nil
	}
	_, _ = fmt.Fprint(s.out, question)
	answer, err := s.line("y")
	if err != nil {
		return false, err
	}
	switch strings.ToLower(answer) {
	case "y", "yes":
		return true, nil
	case "n", "no":
		return false, nil
	}
	return false, fmt.Errorf("answer y or n, not %q", answer)
}

// line reads one line of input without its line ending; an empty line, or the end of the input, gives def.
func (s *session) line(def string) (string, error) {
	l, err := s.in.ReadString('\n')
	if errors.Is(err, io.EOF) && l == "" && def == "" {
		return "", errors.New("unexpected end of input")
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return cmp.Or(strings.TrimRight(l, "\r\n"), def), nil
}

func (s *session) say(mark, format string, args ...any) {
	if mark != "" {
		format = mark + " " + format
	}
	_, _ = fmt.Fprintf(s.out, format+"\n", args...)
}

// serverCommand returns the command the clients run: npx with this exact version when setup was started by the
// npm launcher, so that the server and the skills installed with it stay the same version; this binary otherwise.
func serverCommand(version string, getenv func(string) string) ([]string, error) {
	if getenv("POSTGRES_STEWARD_MCP_LAUNCHER") == "npm" && version != "dev" {
		cmd := []string{"npx", "-y", "postgres-steward-mcp@" + strings.TrimPrefix(version, "v")}
		if runtime.GOOS == "windows" {
			cmd = append([]string{"cmd", "/c"}, cmd...) // npx is a .cmd script there, which a client cannot start directly
		}
		return cmd, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("find the path of this binary: %w", err)
	}
	return []string{exe}, nil
}
