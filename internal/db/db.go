// Package db is the only place that holds a connection to the database: a lazy, bounded pool and two
// transaction runners (read-only and read-write) that apply the session settings and clean up after every call.
package db

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"os/user"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/a-lafon/postgres-steward-mcp/internal/config"
)

// MaxConns is the size of the connection pool: the most connections one server process opens.
const MaxConns = 5

const (
	// serverName starts the application_name of every session of the server.
	serverName = "postgres-steward-mcp"
	// An idle connection is closed after maxConnIdleTime, at the next pass of the pool's health check, so up to
	// maxConnIdleTime + healthCheckPeriod after its last use: short, because the CONNECTION LIMIT of the role counts
	// the idle connections of every server instance that shares it.
	maxConnIdleTime   = 30 * time.Second
	healthCheckPeriod = 10 * time.Second
	pingTimeout       = 5 * time.Second
	connectTimeout    = 10 * time.Second
	cleanupTimeout    = 5 * time.Second
	// MaxRowBytes caps one message from the server, a result row included. The driver holds a row whole before
	// any cell is cut, so without it one large value takes up to a gigabyte per connection.
	MaxRowBytes = 64 << 20
)

// ApplicationName returns the application_name of the server's sessions for the startup parameters of a
// connection URI: serverName, then who runs the server, so that pg_stat_activity and the logs say whose agent a
// session is. That name is the application_name of the URI (or PGAPPNAME) when there is one, otherwise the system
// account of the process. The client declares it and PostgreSQL does not check it: only a role per person is
// verified. The name is written into settingsSQL as a literal, so it keeps letters, digits, ".", "_" and "-" only;
// the rest becomes "_", and PostgreSQL keeps 63 bytes.
func ApplicationName(params map[string]string) string {
	who := params["application_name"]
	if who == "" {
		if u, err := user.Current(); err == nil {
			// Windows writes DOMAIN\user.
			who = u.Username[strings.LastIndexByte(u.Username, '\\')+1:]
		}
	}
	if who == "" {
		return serverName
	}
	name := serverName + "/" + unsafeInName.ReplaceAllString(who, "_")
	return name[:min(len(name), 63)]
}

var unsafeInName = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// settingsSQL returns the statement that sets the session values for the current transaction only, so they hold
// behind any pooler, for the application name app and the search_path of the connection URI, if any, and its arguments.
// application_name is set again: behind PgBouncer, the DISCARD ALL of afterRelease resets it to the value the
// server connection started with, and PgBouncer keeps that value for the client. It is a literal on the first
// line, not a parameter, so that a server that logs statements shows it on the log line that opens each transaction.
// $1 is the statement timeout in milliseconds. Each timeout is the smaller of the server's value and the value the
// session started with, read from pg_settings.reset_val, in milliseconds for these three: what ALTER ROLE, ALTER
// DATABASE, ALTER ROLE … IN DATABASE or the server configuration set, which neither set_config nor SET changes. A 0
// there means no limit, hence the nullif, which least then ignores.
// standard_conforming_strings is forced on because the parser assumes it: off, the server reads \' as an escaped
// quote and the two disagree on where a string ends.
// client_encoding is forced to UTF8 for the same reason: the parser reads UTF-8, and under SJIS, BIG5, GBK or
// GB18030 the server reads a byte of a UTF-8 character and the \ after it as one character.
// $2 is the search_path of the URI, empty for that of the role; it is set per transaction, because PgBouncer before 1.21
// refuses a search_path in the startup packet. The schema of pg_stat_statements and hypopg comes last in it: Supabase, for
// one, installs them in "extensions", where a role does not look by default. public is left out, because a role that does
// not have it lost it on purpose, and pg_catalog, because naming it here would search it after the schemas of the user.
func settingsSQL(app, searchPath string, timeout time.Duration) (sql string, args []any) {
	ms := max(1, int64(math.Ceil(float64(timeout)/float64(time.Millisecond))))
	args = []any{strconv.FormatInt(ms, 10), searchPath}
	sql = `SELECT set_config('application_name', '` + app + `', true),
  set_config('statement_timeout', least(nullif(r.st, 0), $1::bigint)::text, true),
  set_config('lock_timeout', least(nullif(r.lt, 0), 10000)::text, true),
  set_config('idle_in_transaction_session_timeout', least(nullif(r.it, 0), 60000)::text, true),
  set_config('TimeZone', 'UTC', true),
  set_config('DateStyle', 'ISO, YMD', true),
  set_config('IntervalStyle', 'postgres', true),
  set_config('bytea_output', 'hex', true),
  set_config('standard_conforming_strings', 'on', true),
  set_config('client_encoding', 'UTF8', true),
  set_config('search_path', concat_ws(', ', nullif(coalesce(nullif($2, ''), current_setting('search_path')), ''),
    (SELECT string_agg(DISTINCT extnamespace::regnamespace::text, ', ') FROM pg_extension
      WHERE extname IN ('pg_stat_statements', 'hypopg') AND extnamespace::regnamespace::text NOT IN ('public', 'pg_catalog'))), true),
  current_user`
	// One scan of pg_settings: it builds every setting, so one per timeout cost three times as much.
	sql += `
FROM (SELECT max(reset_val::bigint) FILTER (WHERE name = 'statement_timeout') AS st,
    max(reset_val::bigint) FILTER (WHERE name = 'lock_timeout') AS lt,
    max(reset_val::bigint) FILTER (WHERE name = 'idle_in_transaction_session_timeout') AS it
  FROM pg_settings WHERE name IN ('statement_timeout', 'lock_timeout', 'idle_in_transaction_session_timeout')) AS r`
	return sql, args
}

// ConnectError reports a failure to obtain a connection to the database.
type ConnectError struct {
	Err             error
	PasswordCommand bool // the password came from --password-command
}

// Error returns "cannot connect to the database: " followed by the driver message, which holds no password.
func (e *ConnectError) Error() string { return "cannot connect to the database: " + e.Err.Error() }

// Unwrap returns the driver error.
func (e *ConnectError) Unwrap() error { return e.Err }

// Info describes the server: its version and its installed extensions.
type Info struct {
	VersionNum int
	Extensions map[string]string // extname -> extversion
}

// AtLeast reports whether an extension version of the form major.minor is at least major.minor; a version that
// cannot be read counts as older.
func AtLeast(version string, major, minor int) bool {
	ma, mi, ok := strings.Cut(version, ".")
	maj, err1 := strconv.Atoi(ma)
	mnr, err2 := strconv.Atoi(mi)
	return ok && err1 == nil && err2 == nil && (maj > major || maj == major && mnr >= minor)
}

// infoTTL is how long the server info is reused before being read again. It is short because the tools
// that miss an extension answer "run CREATE EXTENSION ...": that advice has to work without a restart.
// A variable so that tests do not have to wait for it.
var infoTTL = 15 * time.Second

// DB is the connection pool of the process and its transaction runners.
type DB struct {
	pool *pgxpool.Pool
	cfg  *config.Config
	// settings is settingsSQL for the application name of this server, its search_path and its timeout.
	settings     string
	settingsArgs []any
	role         atomic.Value // the current_user of the last transaction, a string

	info cached[Info]
	// hypopg says whether it is installed, for the releases that find info stale: execute_sql never reads info, and each
	// of its calls would then cost one more round trip.
	hypopg  cached[bool]
	vectors cached[map[uint32]bool]    // the answer of VectorTypes
	hidden  cached[map[[2]string]bool] // the answer of HiddenRows

	audited     atomic.Bool // the role audit has started, and has not failed
	auditFailed sync.Once   // logs the first failure of the role audit; later ones stay silent
}

// cached is an answer of the server, reused for infoTTL. The caller that finds it stale reads it again.
type cached[T any] struct {
	mu   sync.Mutex
	v    T
	read time.Time
}

func (c *cached[T]) get() (v T, fresh bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.v, time.Since(c.read) < infoTTL
}

func (c *cached[T]) set(v T) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.v, c.read = v, time.Now()
}

// ParseError is the error of a connection URI that the driver cannot read, without the URI that its message quotes: the
// driver misses a password there, as in "password = secret".
func ParseError(err error) error {
	text := err.Error()
	if i := strings.LastIndex(text, "`: "); i >= 0 {
		text = text[i+3:]
	}
	if strings.HasPrefix(text, "failed to parse as keyword/value") { // it names a word, which can be a part of the password
		text = "it must be key=value pairs, with quotes around a value that holds a space"
	}
	return errors.New("parse database URI: " + text)
}

// New builds the pool. It opens no connection: the first one is opened by the first call.
func New(cfg *config.Config) (*DB, error) {
	pc, err := pgxpool.ParseConfig(cfg.DSN)
	if err != nil {
		return nil, ParseError(err)
	}
	pc.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	pc.ConnConfig.MaxProtocolMessageBodyLen = MaxRowBytes
	// Only application_name travels in the startup packet: PgBouncer refuses the timeouts there, and
	// refuses a search_path before 1.21. The user's search_path is kept and set per transaction.
	searchPath := pc.ConnConfig.RuntimeParams["search_path"]
	// Whatever the driver did not recognise as a connection option is in that same map, so dropping it
	// silently would hide a misspelling. A misspelled TLS option is the dangerous one: the connection
	// would fall back to sslmode=prefer, which encrypts without checking the server's certificate.
	for k := range pc.ConnConfig.RuntimeParams {
		switch {
		case k == "search_path" || k == "application_name":
		case strings.HasPrefix(k, "ssl"):
			return nil, fmt.Errorf("database URI: %q is not a connection option; the TLS options are sslmode, sslrootcert, sslcert, sslkey and sslpassword, and a misspelled one would leave the server's certificate unchecked", k)
		default:
			log.Printf("database URI: %q is ignored: a server setting cannot travel in the connection, because a transaction pooler refuses it there", k)
		}
	}
	pc.ConnConfig.RuntimeParams = map[string]string{"application_name": ApplicationName(pc.ConnConfig.RuntimeParams)}
	pc.ConnConfig.ConnectTimeout = cmp.Or(pc.ConnConfig.ConnectTimeout, connectTimeout)
	// Set after parsing so that pool_* DSN parameters cannot override them.
	pc.MaxConns, pc.MinConns, pc.MinIdleConns = MaxConns, 0, 0
	pc.MaxConnIdleTime = maxConnIdleTime
	pc.HealthCheckPeriod = healthCheckPeriod
	pc.PingTimeout = pingTimeout
	if cfg.PasswordCommand != "" {
		if err := usePasswordCommand(pc, cfg.DSN, cfg.PasswordCommand); err != nil {
			return nil, err
		}
	}
	d := &DB{cfg: cfg}
	d.settings, d.settingsArgs = settingsSQL(pc.ConnConfig.RuntimeParams["application_name"], searchPath, cfg.StatementTimeout)
	pc.AfterRelease = d.afterRelease
	d.pool, err = pgxpool.NewWithConfig(context.Background(), pc)
	return d, err
}

// Close closes the pool, waiting for the connections in use to be released.
func (d *DB) Close() { d.pool.Close() }

// Role returns the role to name in a GRANT: the one PostgreSQL gave for the last transaction, or the user of the URI
// before the first one. They differ behind the pooler of Supabase, which wants <role>.<project> as the user.
func (d *DB) Role() string {
	if role, ok := d.role.Load().(string); ok {
		return role
	}
	return d.cfg.User()
}

// afterRelease removes the session residue (hypothetical indexes, advisory locks, prepared statements, settings)
// before a connection goes back to the pool. pgxpool gives the hook no context, hence its own timeout.
func (d *DB) afterRelease(conn *pgx.Conn) bool {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	// info goes first: the answer in hypopg can be older, asked for by a release before the extension was installed and
	// stored after info was read.
	info, fresh := d.info.get()
	_, hypopg := info.Extensions["hypopg"]
	if !fresh {
		hypopg, fresh = d.hypopg.get()
	}
	if !fresh {
		// Stale: ask the catalog rather than keep resetting an extension that may be gone, which would fail every
		// release and have the pool rebuild the connection on each call.
		if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'hypopg')").Scan(&hypopg); err != nil {
			return false
		}
		d.hypopg.set(hypopg)
	}
	if hypopg && d.resetHypopg(ctx, conn) != nil {
		return false
	}
	_, err := conn.Exec(ctx, "DISCARD ALL")
	return err == nil
}

// resetHypopg drops the hypothetical indexes of conn. It runs in its own transaction, because hypopg may be in a schema
// outside the search_path: a session-level setting would stay behind on one server connection of a transaction pooler
// and reach another client.
func (d *DB) resetHypopg(ctx context.Context, conn *pgx.Conn) error {
	return pgx.BeginFunc(ctx, conn, func(t pgx.Tx) error {
		if _, err := t.Exec(ctx, "SELECT set_config('search_path', extnamespace::regnamespace::text, true) FROM pg_extension WHERE extname = 'hypopg'"); err != nil {
			return err
		}
		_, err := t.Exec(ctx, "SELECT hypopg_reset()")
		return err
	})
}

// vectorTypesSQL finds the types of the pgvector extension whose text form is a bracketed list of numbers. An
// extension type has no fixed OID, and a type of the same name may belong to a user, so the extension must own it.
const vectorTypesSQL = `SELECT t.oid FROM pg_type t
JOIN pg_depend d ON d.classid = 'pg_type'::regclass AND d.objid = t.oid AND d.deptype = 'e'
JOIN pg_extension e ON e.oid = d.refobjid
WHERE e.extname = 'vector' AND t.typname IN ('vector', 'halfvec')`

// VectorTypes returns the OIDs of pgvector's vector and halfvec types, empty without pgvector. A stale answer is
// read again through t, the caller's transaction, so that a fresh one costs no transaction of its own.
func (d *DB) VectorTypes(ctx context.Context, t pgx.Tx) (map[uint32]bool, error) {
	if types, fresh := d.vectors.get(); fresh {
		return types, nil
	}
	rows, _ := t.Query(ctx, vectorTypesSQL) // rows holds the error
	oids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
	if err != nil {
		return nil, err
	}
	types := make(map[uint32]bool, len(oids))
	for _, oid := range oids {
		types[oid] = true
	}
	d.vectors.set(types)
	return types, nil
}

// hiddenRowsSQL finds the tables of which row-level security may hide rows from the role: those where it applies to the
// role, unless one policy opens every row to it and none is restrictive. A view with security_invoker hides the same rows
// as the tables it reads.
const hiddenRowsSQL = `WITH RECURSIVE hidden AS (
  SELECT c.oid FROM pg_class c WHERE c.relrowsecurity AND row_security_active(c.oid) AND NOT EXISTS (
    SELECT 1 FROM pg_policy p WHERE p.polrelid = c.oid AND p.polcmd IN ('r', '*')
      AND EXISTS (SELECT 1 FROM unnest(p.polroles) r WHERE r = 0 OR pg_has_role(r, 'USAGE'))
    HAVING bool_and(p.polpermissive) AND bool_or(pg_get_expr(p.polqual, p.polrelid) = 'true'))
  UNION
  SELECT v.oid FROM hidden h
    JOIN pg_depend d ON d.refclassid = 'pg_class'::regclass AND d.refobjid = h.oid AND d.classid = 'pg_rewrite'::regclass
    JOIN pg_rewrite w ON w.oid = d.objid
    JOIN pg_class v ON v.oid = w.ev_class
  WHERE EXISTS (SELECT 1 FROM pg_options_to_table(v.reloptions) WHERE option_name = 'security_invoker' AND option_value::bool))
SELECT n.nspname::text, c.relname::text, pg_table_is_visible(c.oid)
FROM hidden JOIN pg_class c USING (oid) JOIN pg_namespace n ON n.oid = c.relnamespace`

// HiddenRows returns the tables and views of which row-level security may hide rows from the role, by schema and name,
// and with an empty schema for those the search_path finds. A stale answer is read again through t, as in VectorTypes.
func (d *DB) HiddenRows(ctx context.Context, t pgx.Tx) (map[[2]string]bool, error) {
	if tables, fresh := d.hidden.get(); fresh {
		return tables, nil
	}
	rows, err := Select[struct {
		Schema, Name string
		Visible      bool
	}](ctx, t, hiddenRowsSQL)
	if err != nil {
		return nil, err
	}
	tables := map[[2]string]bool{}
	for _, r := range rows {
		tables[[2]string{r.Schema, r.Name}] = true
		if r.Visible {
			tables[[2]string{"", r.Name}] = true
		}
	}
	d.hidden.set(tables)
	return tables, nil
}

// tx wraps pgx.Tx so that every statement travels on the extended protocol, which accepts a single statement.
// pgx's Exec without arguments would otherwise use the simple protocol, which runs several.
type tx struct{ pgx.Tx }

// Exec runs sql through Query, drains the rows and returns the command tag.
func (t tx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	rows, _ := t.Query(ctx, sql, args...) // rows holds the error
	rows.Close()                          // drains the remaining rows, which fixes the command tag
	return rows.CommandTag(), rows.Err()
}

// Begin opens a savepoint, wrapped the same way.
func (t tx) Begin(ctx context.Context) (pgx.Tx, error) {
	sp, err := t.Tx.Begin(ctx)
	return tx{sp}, err
}

// Select runs sql in t and reads every row into a T, a struct, by the position of its exported fields.
func Select[T any](ctx context.Context, t pgx.Tx, sql string, args ...any) ([]T, error) {
	rows, _ := t.Query(ctx, sql, args...) // rows holds the error
	return pgx.CollectRows(rows, pgx.RowToStructByPos[T])
}

// ReadOnly runs fn in a READ ONLY transaction that is always rolled back.
func (d *DB) ReadOnly(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	return d.run(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly}, fn)
}

// ReadWrite runs fn in a transaction that is committed when fn succeeds and rolled back otherwise.
// Tools call it only in unrestricted mode.
func (d *DB) ReadWrite(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	return d.run(ctx, pgx.TxOptions{}, fn)
}

func (d *DB) run(ctx context.Context, opts pgx.TxOptions, fn func(context.Context, pgx.Tx) error) error {
	for attempt := 0; ; attempt++ {
		c, err := d.pool.Acquire(ctx)
		if err != nil {
			if attempt == 0 && retryable(ctx, err) {
				continue
			}
			return &ConnectError{Err: err, PasswordCommand: d.cfg.PasswordCommand != ""}
		}
		// Before the audit: on an older server it fails on every call, with an error nobody can act on.
		if err := CheckVersion(c.Conn().PgConn().ParameterStatus("server_version")); err != nil {
			c.Release()
			return err
		}
		d.startAudit()
		t, limit, err := d.begin(ctx, c, opts)
		if err != nil {
			// A connection pgx has closed under us (backend killed) counts as a connection error too.
			dead := c.Conn().IsClosed() && ctx.Err() == nil
			discard(ctx, c)
			if attempt == 0 && (dead || retryable(ctx, err)) {
				continue
			}
			return err
		}
		err = finish(ctx, c, t, opts.AccessMode != pgx.ReadOnly, fn)
		if pe, ok := errors.AsType[*pgconn.PgError](err); ok && pe.Code == "57014" {
			return &TimeoutError{Limit: limit, Err: err}
		}
		return err
	}
}

// TimeoutError is an error of a runner's statement that PostgreSQL canceled (SQLSTATE 57014), with the
// statement_timeout that was in force, written as PostgreSQL shows it ("3s", "1500ms"). That value is the smaller of
// the flag and the role's or the database's, so only the transaction knows it, and an aborted one cannot be asked.
type TimeoutError struct {
	Limit string
	Err   error
}

// Error returns the message of the underlying error.
func (e *TimeoutError) Error() string { return e.Err.Error() }

// Unwrap returns the underlying error.
func (e *TimeoutError) Unwrap() error { return e.Err }

// begin opens the transaction and applies the session settings; nothing of the caller's function has run yet. It
// returns the statement_timeout in force, which set_config returns.
func (d *DB) begin(ctx context.Context, c *pgxpool.Conn, opts pgx.TxOptions) (tx, string, error) {
	pt, err := c.BeginTx(ctx, opts)
	if err != nil {
		return tx{}, "", err
	}
	rows, _ := pt.Query(ctx, d.settings, d.settingsArgs...) // rows holds the error
	set, err := pgx.CollectExactlyOneRow(rows, pgx.CollectableRow.Values)
	if err != nil {
		_ = pt.Rollback(context.WithoutCancel(ctx))
		return tx{}, "", err
	}
	role, _ := set[len(set)-1].(string)
	d.role.Store(role)
	limit, _ := set[1].(string) // the column of statement_timeout
	return tx{pt}, limit, nil
}

// finish runs fn, ends the transaction and gives the connection back, also when fn panics. It commits only when
// write is set and fn succeeded.
func finish(ctx context.Context, c *pgxpool.Conn, t tx, write bool, fn func(context.Context, pgx.Tx) error) (err error) {
	commit := false
	defer func() {
		// The time to end the transaction starts here: fn may have taken longer than that.
		endCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		var endErr error
		if !commit {
			endErr = t.Rollback(endCtx)
		} else if endErr = t.Commit(endCtx); endErr != nil {
			err = fmt.Errorf("commit: %w", endErr)
		}
		// A transaction that cannot be ended leaves the connection unusable: close it.
		if endErr != nil {
			discard(endCtx, c)
			return
		}
		c.Release()
	}()
	err = fn(ctx, t)
	commit = write && err == nil
	return err
}

// discard closes the connection so that the pool destroys it on release.
func discard(ctx context.Context, c *pgxpool.Conn) {
	_ = c.Conn().Close(context.WithoutCancel(ctx))
	c.Release()
}

// retryable reports whether err, raised before any statement of the caller ran, deserves one more attempt.
// A timeout is not retried: a second attempt would double the wait.
func retryable(ctx context.Context, err error) bool {
	return ctx.Err() == nil && isConnError(err)
}

// isConnError reports whether err is a connection error: SQLSTATE class 08, 57P01 to 57P03, or a network error.
func isConnError(err error) bool {
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok {
		return strings.HasPrefix(pe.Code, "08") || slices.Contains([]string{"57P01", "57P02", "57P03"}, pe.Code)
	}
	ne, ok := errors.AsType[net.Error](err)
	return ok && !ne.Timeout() || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed)
}

// Info returns the server version and installed extensions, fetched on first use and cached on success.
func (d *DB) Info(ctx context.Context) (Info, error) {
	if info, fresh := d.info.get(); fresh {
		return info, nil
	}
	info := Info{Extensions: map[string]string{}}
	err := d.ReadOnly(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var v string
		if err := tx.QueryRow(ctx, "SELECT current_setting('server_version_num')").Scan(&v); err != nil {
			return err
		}
		var err error
		if info.VersionNum, err = strconv.Atoi(v); err != nil {
			return fmt.Errorf("parse server_version_num %q: %w", v, err)
		}
		extensions, err := Select[struct{ Name, Version string }](ctx, tx, "SELECT extname, extversion FROM pg_extension")
		for _, e := range extensions {
			info.Extensions[e.Name] = e.Version
		}
		return err
	})
	if err != nil {
		return Info{}, fmt.Errorf("load server info: %w", err)
	}
	d.info.set(info)
	return info, nil
}
