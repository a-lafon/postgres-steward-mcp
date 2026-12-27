// Package config turns the command line and the environment into a validated Config.
package config

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/a-lafon/postgres-steward-mcp/internal/safesql"
)

// Groups lists the tool groups, in the order used by error messages.
var Groups = []string{"schema", "query", "explain", "stats", "health", "index", "locks"}

// Access modes.
const (
	// Restricted is the default access mode: read-only, with the SQL safety checks.
	Restricted = "restricted"
	// Unrestricted lets tools modify the database.
	Unrestricted = "unrestricted"
)

// Transports.
const (
	// Stdio serves MCP over stdin and stdout.
	Stdio = "stdio"
	// StreamableHTTP serves MCP streamable HTTP on /mcp.
	StreamableHTTP = "streamable-http"
	// SSE serves the deprecated MCP SSE transport on /sse.
	SSE = "sse"
)

// Config is the effective configuration of one server process.
type Config struct {
	DSN                           string
	AccessMode                    string // Restricted or Unrestricted
	Transport                     string // Stdio, StreamableHTTP or SSE
	Host                          string // HTTP transports: bind address
	Port                          int    // HTTP transports: bind port
	AllowRemote                   bool   // HTTP transports: allow a non-loopback Host
	AllowedHosts, AllowedOrigins  []string
	Tools                         []string // enabled groups, "all" expanded
	MaxRows, MaxRowsLimit         int
	MaxBytes, MaxCell             int
	MaxCellLimit                  int
	StatementTimeout              time.Duration
	AllowFunctions, DenyFunctions []string
	PasswordCommand               string // shell command that prints the password of each new connection, or empty
	RequireObserver               bool   // refuse to start when the role reads a user table
	ShowVersion                   bool   // --version: Parse returned before any other validation
}

// ToolEnabled reports whether the tool group is enabled by --tools.
func (c *Config) ToolEnabled(group string) bool {
	return slices.Contains(c.Tools, group)
}

// User returns the role the connection URI logs in as, from the libpq defaults when the URI names none.
func (c *Config) User() string {
	pc, err := pgconn.ParseConfig(c.DSN)
	if err != nil {
		return ""
	}
	return pc.User
}

// Redacted returns the target as user@host:port/db, without the password.
func (c *Config) Redacted() string {
	pc, err := pgconn.ParseConfig(c.DSN)
	if err != nil {
		return "(unparsable database URI)"
	}
	return fmt.Sprintf("%s@%s:%d/%s", pc.User, pc.Host, pc.Port, pc.Database)
}

// Parse reads the flags in args (without the program name) and the environment.
// The returned error text is meant to be printed after "error: ".
func Parse(args []string, env func(string) string) (*Config, error) {
	c := &Config{Port: 8000, MaxRows: 100, MaxRowsLimit: 1000, MaxBytes: 32768, MaxCell: 200, MaxCellLimit: 10000, StatementTimeout: 30 * time.Second}
	fs := flag.NewFlagSet("postgres-steward-mcp", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	integer := func(dst *int) setter { return parsed(dst, strconv.Atoi, "an integer") }

	var tools, sseHost string
	var ssePort int
	fs.StringVar(&c.AccessMode, "access-mode", Restricted, "")
	fs.StringVar(&c.Transport, "transport", Stdio, "")
	fs.StringVar(&c.Host, "host", "", "")
	fs.StringVar(&sseHost, "sse-host", "", "")
	fs.Var(integer(&c.Port), "port", "")
	fs.Var(integer(&ssePort), "sse-port", "")
	fs.BoolVar(&c.AllowRemote, "allow-remote", false, "")
	fs.Var((*csvValue)(&c.AllowedHosts), "allowed-hosts", "")
	fs.Var((*csvValue)(&c.AllowedOrigins), "allowed-origins", "")
	fs.StringVar(&tools, "tools", "all", "")
	fs.Var(integer(&c.MaxRows), "max-rows", "")
	fs.Var(integer(&c.MaxRowsLimit), "max-rows-limit", "")
	fs.Var(integer(&c.MaxBytes), "max-bytes", "")
	fs.Var(integer(&c.MaxCell), "max-cell", "")
	fs.Var(integer(&c.MaxCellLimit), "max-cell-limit", "")
	fs.Var(parsed(&c.StatementTimeout, time.ParseDuration, "a duration (for example 30s)"), "statement-timeout", "")
	fs.Var((*listValue)(&c.AllowFunctions), "allow-function", "")
	fs.Var((*listValue)(&c.DenyFunctions), "deny-function", "")
	fs.Func("password-command", "", func(s string) error {
		if strings.TrimSpace(s) == "" {
			return errors.New("must not be empty")
		}
		c.PasswordCommand = s
		return nil
	})
	fs.BoolVar(&c.RequireObserver, "require-observer", false, "")
	fs.BoolVar(&c.ShowVersion, "version", false, "")

	// The standard flag package stops at the first positional argument: parse again after each one.
	var positional []string
	for rest := args; len(rest) > 0; {
		if err := fs.Parse(rest); err != nil {
			return nil, flagError(err)
		}
		if rest = fs.Args(); len(rest) > 0 {
			positional, rest = append(positional, rest[0]), rest[1:]
		}
	}
	if c.ShowVersion {
		return c, nil
	}

	switch envURI := env("DATABASE_URI"); {
	case envURI != "" && len(positional) > 0 && envURI != positional[0]:
		// A client that passes its own environment to the server (Gemini CLI) can carry a DATABASE_URI
		// exported for something else; picking either would connect to a database nobody chose.
		return nil, errors.New("DATABASE_URI and the URI argument differ: keep one of them")
	case envURI != "":
		c.DSN = envURI
	case len(positional) > 0:
		c.DSN = positional[0]
	default:
		return nil, errors.New("no database URI: pass it as an argument or set DATABASE_URI")
	}
	if len(positional) > 1 {
		return nil, fmt.Errorf("unexpected argument %q", positional[1])
	}

	if c.AccessMode != Restricted && c.AccessMode != Unrestricted {
		return nil, fmt.Errorf("--access-mode: must be %s or %s", Restricted, Unrestricted)
	}
	switch c.Transport {
	case Stdio:
		c.Host, c.Port, c.AllowedHosts, c.AllowedOrigins = "", 0, nil, nil // not checked, not used
	case StreamableHTTP, SSE:
		given := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
		if err := c.resolveHTTP(sseHost, ssePort, given); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("--transport: unknown transport %q (valid: %s, %s, %s)", c.Transport, Stdio, StreamableHTTP, SSE)
	}
	var err error
	if c.Tools, err = parseTools(tools); err != nil {
		return nil, err
	}
	for _, chk := range []struct {
		name string
		v, n int
	}{{"max-rows", c.MaxRows, 1}, {"max-rows-limit", c.MaxRowsLimit, 1}, {"max-bytes", c.MaxBytes, 1024}, {"max-cell", c.MaxCell, 16}, {"max-cell-limit", c.MaxCellLimit, 16}} {
		if chk.v < chk.n {
			return nil, fmt.Errorf("--%s: %d is below the minimum %d", chk.name, chk.v, chk.n)
		}
	}
	if c.MaxRows > c.MaxRowsLimit {
		return nil, fmt.Errorf("--max-rows: %d exceeds --max-rows-limit %d", c.MaxRows, c.MaxRowsLimit)
	}
	if c.MaxCell > c.MaxCellLimit {
		return nil, fmt.Errorf("--max-cell: %d exceeds --max-cell-limit %d", c.MaxCell, c.MaxCellLimit)
	}
	if c.StatementTimeout <= 0 {
		return nil, errors.New("--statement-timeout: must be greater than 0")
	}
	// The policy owns the pattern rules, and names the flag in its error;
	// building one here turns a bad pattern into a flag error instead of a
	// panic when a tool registers.
	if _, err := safesql.NewPolicy(c.AllowFunctions, c.DenyFunctions); err != nil {
		return nil, fmt.Errorf("--%w", err)
	}
	return c, nil
}

var hostName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)

// resolveHTTP applies the aliases, then checks the HTTP fields of c. given holds the names of the flags in use.
func (c *Config) resolveHTTP(sseHost string, ssePort int, given map[string]bool) error {
	if c.Host != "" && sseHost != "" && c.Host != sseHost {
		return errors.New("--sse-host conflicts with --host")
	}
	if given["port"] && given["sse-port"] && c.Port != ssePort {
		return errors.New("--sse-port conflicts with --port")
	}
	c.Host = cmp.Or(c.Host, sseHost, "127.0.0.1")
	if given["sse-port"] {
		c.Port = ssePort
	}
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("--port: %d is not between 1 and 65535", c.Port)
	}
	if net.ParseIP(c.Host) == nil && !hostName.MatchString(c.Host) {
		return fmt.Errorf("--host: %q is not an IP address or a host name", c.Host)
	}
	if !c.AllowRemote && !IsLoopback(c.Host) {
		return fmt.Errorf("--host %s: binding a non-loopback address requires --allow-remote", c.Host)
	}
	for i, h := range c.AllowedHosts {
		c.AllowedHosts[i] = strings.TrimSpace(h)
		if c.AllowedHosts[i] == "" {
			return errors.New("--allowed-hosts: empty entry")
		}
	}
	for i, o := range c.AllowedOrigins {
		c.AllowedOrigins[i] = strings.TrimSpace(o)
		u, err := url.Parse(c.AllowedOrigins[i])
		if err != nil || u.Scheme == "" || u.Host == "" || u.Path != "" {
			return fmt.Errorf("--allowed-origins: invalid origin %q (want scheme://host[:port])", o)
		}
	}
	return nil
}

// IsLoopback reports whether host is the name localhost or an address of 127.0.0.0/8 or ::1.
func IsLoopback(host string) bool {
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

func parseTools(s string) ([]string, error) {
	var out []string
	for _, g := range strings.Split(s, ",") {
		g = strings.TrimSpace(g)
		if g == "all" {
			return slices.Clone(Groups), nil
		}
		if !slices.Contains(Groups, g) {
			return nil, fmt.Errorf("--tools: unknown group %q (valid: %s, all)", g, strings.Join(Groups, ", "))
		}
		out = append(out, g)
	}
	return out, nil
}

// flagErrors says "--name: reason" for each error of the flag package.
var flagErrors = map[*regexp.Regexp]string{
	regexp.MustCompile(`^invalid value ".*" for flag -(\S+): (.*)$`): "--$1: $2",
	regexp.MustCompile(`^flag provided but not defined: -(\S+)$`):    "--$1: unknown flag",
	regexp.MustCompile(`^flag needs an argument: -(\S+)$`):           "--$1: needs a value",
}

func flagError(err error) error {
	for text, reason := range flagErrors {
		if text.MatchString(err.Error()) {
			return errors.New(text.ReplaceAllString(err.Error(), reason))
		}
	}
	return err // flag.ErrHelp, or an error whose text stays: an invalid boolean value, a bad flag syntax
}

// setter is a flag whose text goes through a function.
type setter func(string) error

func (setter) String() string       { return "" }
func (f setter) Set(s string) error { return f(s) }

// parsed is a flag that parse reads into dst. what says, in the error, what the text should have been.
func parsed[T any](dst *T, parse func(string) (T, error), what string) setter {
	return func(s string) error {
		v, err := parse(s)
		if err != nil {
			return fmt.Errorf("%q is not %s", s, what)
		}
		*dst = v
		return nil
	}
}

type listValue []string

func (l *listValue) String() string { return strings.Join(*l, ",") }
func (l *listValue) Set(s string) error {
	*l = append(*l, s)
	return nil
}

// csvValue is a repeatable flag whose values are comma lists.
type csvValue []string

func (l *csvValue) String() string { return strings.Join(*l, ",") }
func (l *csvValue) Set(s string) error {
	*l = append(*l, strings.Split(s, ",")...)
	return nil
}
