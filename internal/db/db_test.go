package db

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/a-lafon/postgres-steward-mcp/internal/config"
	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

// newDB is New for a command line, flags and database URI. The pool is closed when the test ends.
func newDB(t testing.TB, args ...string) (*DB, error) {
	t.Helper()
	cfg, err := config.Parse(args, func(string) string { return "" })
	test.NoErr(t, err)
	d, err := New(cfg)
	if err == nil {
		t.Cleanup(d.Close)
	}
	return d, err
}

// open is newDB for a command line that New accepts.
func open(t testing.TB, args ...string) *DB {
	t.Helper()
	d, err := newDB(t, args...)
	test.NoErr(t, err)
	return d
}

// The name ends up in a SQL literal and in application_name, which PostgreSQL cuts at 63 bytes.
func TestApplicationName(t *testing.T) {
	for who, want := range map[string]string{
		"azAZ09._-":              "azAZ09._-",
		"`{@[/:":                 "______",
		"o'brien; DROP":          "o_brien__DROP",
		"élodie martin":          "_lodie_martin",
		`a\b/c`:                  "a_b_c",
		strings.Repeat("n", 100): strings.Repeat("n", 42),
	} {
		test.Equal(t, ApplicationName(map[string]string{"application_name": who}), "postgres-steward-mcp/"+want, who)
	}
	// Without a name in the URI it is the system account of the process, or the server name alone.
	test.Match(t, ApplicationName(nil), `^postgres-steward-mcp(/[A-Za-z0-9._-]{1,42})?$`)
}

// Only application_name travels in the startup packet: a pooler refuses the rest there. The search_path of the user is
// kept, for begin to set, and a setting that is dropped is reported.
func TestPoolConfig(t *testing.T) {
	me := ApplicationName(nil)
	for _, tt := range []struct {
		options, app, searchPath, log string
		connect                       time.Duration
	}{
		{options: "", app: me, connect: 10 * time.Second},
		{options: "connect_timeout=3&application_name=x", app: "postgres-steward-mcp/x", connect: 3 * time.Second},
		{options: "search_path=audit,public&timezone=UTC", app: me, searchPath: "audit,public", connect: 10 * time.Second,
			log: `database URI: "timezone" is ignored: a server setting cannot travel in the connection, because a transaction pooler refuses it there` + "\n"},
		{options: "pool_max_conns=50&pool_min_conns=10&pool_min_idle_conns=10&pool_max_conn_idle_time=1h&pool_health_check_period=1h", app: me, connect: 10 * time.Second},
	} {
		logs := test.Log(t)
		d := open(t, "postgres://u@h/db?"+tt.options)
		pc := d.pool.Config()
		test.Equal(t, fmt.Sprint(pc.MaxConns, pc.MinConns, pc.MinIdleConns, pc.MaxConnIdleTime, pc.HealthCheckPeriod, pc.PingTimeout,
			pc.ConnConfig.DefaultQueryExecMode, pc.ConnConfig.MaxProtocolMessageBodyLen), "5 0 0 30s 10s 5s exec 67108864", tt.options)
		test.Equal(t, pc.ConnConfig.ConnectTimeout, tt.connect, tt.options)
		test.Equal(t, pc.ConnConfig.RuntimeParams, map[string]string{"application_name": tt.app}, tt.options)
		test.Equal(t, d.settingsArgs[1], any(tt.searchPath), tt.options)
		test.Equal(t, logs.String(), tt.log, tt.options)
		test.Equal(t, d.pool.Stat().TotalConns(), 0, "connections before the first call")
	}
}

// A misspelled TLS option must not be dropped like a setting: the connection would fall back to sslmode=prefer, which
// encrypts without checking the certificate of the server.
func TestNewRefusals(t *testing.T) {
	_, err := newDB(t, "postgres://u@h/db?sslmod=verify-full")
	test.Err(t, err, `database URI: "sslmod" is not a connection option; the TLS options are `)
	test.Equal(t, open(t, "postgres://u@h/db?sslmode=verify-full").pool.Config().ConnConfig.TLSConfig.InsecureSkipVerify, false)
	for _, dsn := range []string{"postgres://u:s3cret@h:notaport/db", "host=h password = s3cret port=notaport", "password = 's3`cret' port=x"} {
		_, err = newDB(t, dsn)
		test.Err(t, err, "parse database URI: invalid port")
		test.Lacks(t, fmt.Sprint(err), "s3", "cret")
	}
	_, err = newDB(t, "host=h password=s3 cret port=5432")
	test.Err(t, err, "parse database URI: it must be key=value pairs, with quotes around a value that holds a space")
}

func TestRetryable(t *testing.T) {
	pg := func(code string) error { return fmt.Errorf("x: %w", &pgconn.PgError{Code: code}) }
	for err, want := range map[error]bool{
		pg("08000"): true, pg("08006"): true, pg("57P01"): true, pg("57P02"): true, pg("57P03"): true,
		&net.OpError{Op: "read", Err: syscall.ECONNRESET}: true, io.EOF: true, io.ErrUnexpectedEOF: true, net.ErrClosed: true,
		pg("57014"): false, pg("25006"): false, pg("42601"): false, pg("28P01"): false,
		errors.New("boom"): false, context.DeadlineExceeded: false,
	} {
		test.Equal(t, retryable(context.Background(), err), want, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	test.Equal(t, retryable(ctx, io.EOF), false, "canceled call")
}

// A connection that fails is tried once more, except after a timeout: it would double the wait.
func TestUnreachable(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	test.NoErr(t, err)
	defer func() { _ = silent.Close() }()
	for _, tt := range []struct {
		addr            string
		calls, attempts int64
	}{
		{"127.0.0.1:1", 2, 4}, // the second call tries again: a failure is not cached
		{silent.Addr().String(), 1, 1},
	} {
		d := open(t, "postgres://u:s3cret@"+tt.addr+"/db?sslmode=disable&connect_timeout=1")
		for range tt.calls {
			_, err := d.Info(context.Background())
			_, ok := errors.AsType[*ConnectError](err)
			test.Equal(t, ok, true, "a ConnectError: ", err)
			test.Err(t, err, "load server info: cannot connect to the database: ")
			test.Lacks(t, fmt.Sprint(err), "s3cret")
		}
		test.Equal(t, d.pool.Stat().NewConnsCount(), tt.attempts, tt.addr)
	}
}

// Closing the pool under the audit, as a refusal of --require-observer does, is a shutdown: it logs no failure, whether
// the audit waits for its connection or asks for one.
func TestRoleAuditStoppedByClose(t *testing.T) {
	logs := test.Log(t)
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	test.NoErr(t, err)
	defer func() { _ = silent.Close() }()
	d := open(t, "postgres://u@"+silent.Addr().String()+"/db?sslmode=disable")
	ended := make(chan struct{})
	go func() {
		d.runAudit()
		close(ended)
	}()
	c, err := silent.Accept()
	test.NoErr(t, err)
	_, err = c.Read(make([]byte, 1)) // from now on the audit waits for an answer
	test.NoErr(t, err)
	d.Close()
	<-ended
	d.runAudit()
	test.Equal(t, logs.String(), "")
}

func TestCheckVersion(t *testing.T) {
	const tooOld = "PostgreSQL 14 or later is needed: this server is PostgreSQL "
	for version, want := range map[string]string{
		"13.14": tooOld + "13.14", "13.14 (Debian 13.14-1.pgdg120+1)": tooOld + "13.14", "9.6.24": tooOld + "9.6.24", "13beta1": tooOld + "13beta1",
		"14.0": "<nil>", "15.18": "<nil>", "18.1 (Debian 18.1-1.pgdg13+2)": "<nil>", "19devel": "<nil>",
		"": "<nil>", "unknown": "<nil>", // a pooler that reports no version refuses nothing
	} {
		test.Equal(t, fmt.Sprint(CheckVersion(version)), want, version)
	}
}

// The denylist was checked against the majors of the CI matrix: the two constants must follow it.
func TestTestedMajors(t *testing.T) {
	ci, err := os.ReadFile("../../.github/workflows/ci.yml")
	test.NoErr(t, err)
	test.Match(t, string(ci), fmt.Sprintf(`pg_major: \[%d, .*\b%d\]`, oldestTestedMajor, newestTestedMajor))
	test.Equal(t, versionWarning(newestTestedMajor*10000+4), "")
	test.Equal(t, versionWarning((newestTestedMajor+1)*10000), fmt.Sprintf("WARNING: PostgreSQL %d is newer than %d, the newest version tested: "+
		"restricted mode does not know its new built-in functions; refuse the risky ones with --deny-function", newestTestedMajor+1, newestTestedMajor))
}
