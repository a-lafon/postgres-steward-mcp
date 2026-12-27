package config

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

const uri = "postgres://u@h/db"

// parse is Parse for a command line whose arguments are separated by "|", with databaseURI in the environment.
func parse(args, databaseURI string) (*Config, error) {
	return Parse(strings.FieldsFunc(args, func(r rune) bool { return r == '|' }), func(name string) string {
		return map[string]string{"DATABASE_URI": databaseURI}[name]
	})
}

func TestParse(t *testing.T) {
	http := func(c *Config, host string, port int) { c.Transport, c.Host, c.Port = StreamableHTTP, host, port }
	for args, change := range map[string]func(c *Config){
		"":                              func(*Config) {},
		"--tools=schema":                func(c *Config) { c.Tools = []string{"schema"} },
		"--tools=schema, locks":         func(c *Config) { c.Tools = []string{"schema", "locks"} },
		"--tools=index,all":             func(*Config) {},
		"--max-rows|5|--max-bytes=2048": func(c *Config) { c.MaxRows, c.MaxBytes = 5, 2048 },
		// The lowest values.
		"--max-rows=1|--max-rows-limit=1|--max-bytes=1024|--max-cell=16|--max-cell-limit=16|--statement-timeout=1ns": func(c *Config) {
			c.MaxRows, c.MaxRowsLimit, c.MaxBytes, c.MaxCell, c.MaxCellLimit, c.StatementTimeout = 1, 1, 1024, 16, 16, 1
		},
		"--access-mode=unrestricted|--require-observer|--password-command=echo x": func(c *Config) {
			c.AccessMode, c.RequireObserver, c.PasswordCommand = Unrestricted, true, "echo x"
		},
		"--allow-function=pg_*|--allow-function=public.f|--deny-function=x": func(c *Config) {
			c.AllowFunctions, c.DenyFunctions = []string{"pg_*", "public.f"}, []string{"x"}
		},
		"--host=0.0.0.0|--port=0|--allowed-hosts=a,|--allowed-origins=b":    func(*Config) {}, // stdio ignores them
		"--transport=streamable-http":                                       func(c *Config) { http(c, "127.0.0.1", 8000) },
		"--transport=streamable-http|--port=1":                              func(c *Config) { http(c, "127.0.0.1", 1) },
		"--transport=streamable-http|--sse-port=65535":                      func(c *Config) { http(c, "127.0.0.1", 65535) },
		"--transport=streamable-http|--port=90|--sse-port=90":               func(c *Config) { http(c, "127.0.0.1", 90) },
		"--transport=streamable-http|--host=127.0.0.2":                      func(c *Config) { http(c, "127.0.0.2", 8000) },
		"--transport=streamable-http|--sse-host=::1":                        func(c *Config) { http(c, "::1", 8000) },
		"--transport=streamable-http|--host=LocalHost|--sse-host=LocalHost": func(c *Config) { http(c, "LocalHost", 8000) },
		"--transport=sse|--host=db.internal|--allow-remote|--allowed-hosts=a.internal, b:81|--allowed-hosts=c|--allowed-origins= https://x.example": func(c *Config) {
			http(c, "db.internal", 8000)
			c.Transport, c.AllowRemote, c.AllowedHosts, c.AllowedOrigins = SSE, true, []string{"a.internal", "b:81", "c"}, []string{"https://x.example"}
		},
	} {
		want := Config{DSN: uri, AccessMode: "restricted", Transport: "stdio", Tools: Groups,
			MaxRows: 100, MaxRowsLimit: 1000, MaxBytes: 32768, MaxCell: 200, MaxCellLimit: 10000, StatementTimeout: 30 * time.Second}
		change(&want)
		// The URI comes before the last flag, after it, from the environment, or from both.
		last := strings.LastIndex(args, "|") + 1
		for _, cmd := range [][2]string{{args[:last] + uri + "|" + args[last:], ""}, {args + "|" + uri, ""}, {args, uri}, {args + "|" + uri, uri}} {
			got, err := parse(cmd[0], cmd[1])
			test.NoErr(t, err)
			test.Equal(t, *got, want, cmd)
		}
	}

	c, err := parse("--version|--max-rows=0", "")
	test.NoErr(t, err)
	test.Equal(t, c.ShowVersion, true)
	c = &Config{Tools: []string{"schema"}}
	test.Equal(t, c.ToolEnabled("schema"), true)
	test.Equal(t, c.ToolEnabled("query"), false)
}

func TestParseErrors(t *testing.T) {
	const web = "--transport=sse|"
	for args, want := range map[string]string{
		uri + "|postgres://u@h/db2":            `unexpected argument "postgres://u@h/db2"`,
		uri + "|--tools":                       "--tools: needs a value",
		"--nope":                               "--nope: unknown flag",
		"--require-observer=maybe":             `invalid boolean value "maybe" for -require-observer: parse error`,
		"--deny-function=a.b.c":                `--deny-function: invalid pattern "a.b.c": at most one '.' (schema.name)`,
		"--allow-function=[":                   `--allow-function: invalid pattern "[": syntax error in pattern`,
		"--allow-function=a.":                  `--allow-function: invalid pattern "a.": empty name part`,
		"--password-command= ":                 "--password-command: must not be empty",
		"--tools=schema,foo":                   `--tools: unknown group "foo" (valid: schema, query, explain, stats, health, index, locks, all)`,
		"--max-rows=5000|--max-rows-limit=999": "--max-rows: 5000 exceeds --max-rows-limit 999",
		"--max-cell=500|--max-cell-limit=400":  "--max-cell: 500 exceeds --max-cell-limit 400",
		"--max-rows=0":                         "--max-rows: 0 is below the minimum 1",
		"--max-rows-limit=0":                   "--max-rows-limit: 0 is below the minimum 1",
		"--max-bytes=1023":                     "--max-bytes: 1023 is below the minimum 1024",
		"--max-cell=15":                        "--max-cell: 15 is below the minimum 16",
		"--max-cell-limit=15":                  "--max-cell-limit: 15 is below the minimum 16",
		"--max-rows=abc":                       `--max-rows: "abc" is not an integer`,
		"--statement-timeout=0s":               "--statement-timeout: must be greater than 0",
		"--statement-timeout=5":                `--statement-timeout: "5" is not a duration (for example 30s)`,
		"--access-mode=open":                   "--access-mode: must be restricted or unrestricted",
		"--transport=websocket":                `--transport: unknown transport "websocket" (valid: stdio, streamable-http, sse)`,
		web + "--host=127.0.0.1|--sse-host=0.0.0.0|--allow-remote": "--sse-host conflicts with --host",
		web + "--port=8000|--sse-port=9000":                        "--sse-port conflicts with --port",
		web + "--port=0":                                           "--port: 0 is not between 1 and 65535",
		web + "--sse-port=65536":                                   "--port: 65536 is not between 1 and 65535",
		web + "--host=a b|--allow-remote":                          `--host: "a b" is not an IP address or a host name`,
		web + "--host=0.0.0.0":                                     "--host 0.0.0.0: binding a non-loopback address requires --allow-remote",
		web + "--host=db.internal":                                 "--host db.internal: binding a non-loopback address requires --allow-remote",
		web + "--allowed-hosts=a,":                                 "--allowed-hosts: empty entry",
		web + "--allowed-origins=example.com":                      `--allowed-origins: invalid origin "example.com" (want scheme://host[:port])`,
		web + "--allowed-origins=http://a/b":                       `--allowed-origins: invalid origin "http://a/b" (want scheme://host[:port])`,
	} {
		_, err := parse(args, uri)
		test.Equal(t, fmt.Sprint(err), want, args)
	}
	_, err := parse("", "")
	test.Equal(t, fmt.Sprint(err), "no database URI: pass it as an argument or set DATABASE_URI")
	_, err = parse("postgres://b:secret@h2/db2", uri)
	test.Equal(t, fmt.Sprint(err), "DATABASE_URI and the URI argument differ: keep one of them")
}

// Redacted is written in the log: it never holds the password.
func TestRedacted(t *testing.T) {
	for dsn, want := range map[string][2]string{
		"postgres://u:s3cret@h/db":                          {"u@h:5432/db", "u"},
		"host=h port=5433 user=u password=s3cret dbname=db": {"u@h:5433/db", "u"},
		"postgres://u:s3cret@h:notaport/db":                 {"(unparsable database URI)", ""},
	} {
		c := Config{DSN: dsn}
		test.Equal(t, [2]string{c.Redacted(), c.User()}, want, dsn)
	}
}
