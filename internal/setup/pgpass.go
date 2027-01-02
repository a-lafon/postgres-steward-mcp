package setup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
)

// pgpassPath returns the pgpass file the driver reads: PGPASSFILE, else %APPDATA%\postgresql\pgpass.conf on
// Windows, else ~/.pgpass. It returns "" when the home directory is unknown.
func pgpassPath(getenv func(string) string) string {
	if p := getenv("PGPASSFILE"); p != "" {
		return p
	}
	if runtime.GOOS == "windows" {
		if a := getenv("APPDATA"); a != "" {
			return filepath.Join(a, "postgresql", "pgpass.conf")
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".pgpass")
}

// displayPath shortens a path under the home directory to ~/...
func displayPath(p string) string {
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, home+string(filepath.Separator)) {
		return "~" + p[len(home):]
	}
	return p
}

// storePassword writes the password of the bare URI to the pgpass file, then connects with the bare URI to prove the
// driver finds it there; not when pending is set, for a role that does not log in yet.
func (s *session) storePassword(ctx context.Context, bare, password string, pending bool) error {
	path := pgpassPath(s.getenv)
	if path == "" {
		return errors.New("no home directory to put the pgpass file in: set PGPASSFILE, or use --inline")
	}
	key, err := pgpassKey(bare)
	if err != nil {
		return err
	}
	if err := writePgpass(path, key, password); err != nil {
		return err
	}
	if !pending {
		if _, err := check(ctx, bare); err != nil {
			return fmt.Errorf("%s was written, but the connection without a password still fails: %w", displayPath(path), err)
		}
	}
	s.say("✓", "Password stored in %s (readable by you only)", displayPath(path))
	return nil
}

// readPgpass returns the password of the first line of the pgpass file at path whose four fields are key, without
// wildcards, or nil when there is none; and the lines that are not for key. A missing file holds no line.
func readPgpass(path string, key [4]string) (password *string, others []string, err error) {
	b, err := os.ReadFile(path) // #nosec G304 -- the pgpass file of the user
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, err
	}
	if len(b) == 0 {
		return nil, nil, nil
	}
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		f := pgpassFields(strings.TrimSuffix(l, "\r"))
		if len(f) != 5 || [4]string(f[:4]) != key || strings.HasPrefix(l, "#") {
			others = append(others, l)
		} else if password == nil {
			password = &f[4]
		}
	}
	return password, others, nil
}

// pgpassKey returns the host, port, database and user under which the driver looks the password up for dsn:
// the values it resolves itself, with localhost for a Unix socket.
func pgpassKey(dsn string) ([4]string, error) {
	pc, err := pgconn.ParseConfig(dsn)
	if err != nil {
		return [4]string{}, db.ParseError(err)
	}
	host := pc.Host
	if network, _ := pgconn.NetworkAddress(pc.Host, pc.Port); network == "unix" {
		host = "localhost"
	}
	return [4]string{host, strconv.Itoa(int(pc.Port)), pc.Database, pc.User}, nil
}

// writePgpass sets the password of key in the pgpass file at path: it removes the lines with the same four fields
// and puts the new one first, since the driver takes the first line that matches and an earlier wildcard line would
// hide it; every other line is kept. The file is replaced atomically, through its symbolic link if it is one, and
// left readable by its owner only, which libpq requires.
func writePgpass(path string, key [4]string, password string) error {
	var fields []string
	for _, f := range append(key[:], password) {
		fields = append(fields, strings.NewReplacer(`\`, `\\`, `:`, `\:`).Replace(f))
	}
	entry := strings.Join(fields, ":")
	if strings.ContainsAny(entry, "\r\n") {
		return errors.New("a pgpass line cannot hold a line break, and the host, database, user or password has one: use --inline")
	}
	// Writing through the link keeps a pgpass file that dotfiles manage as a link. A dangling link is replaced.
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	_, others, err := readPgpass(path, key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	critical.Lock()
	defer critical.Unlock()
	tmp, err := os.CreateTemp(filepath.Dir(path), ".pgpass-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // fails harmlessly once renamed
	_, err = tmp.WriteString(strings.Join(append([]string{entry}, others...), "\n") + "\n")
	if err := cmp.Or(err, tmp.Chmod(0o600), tmp.Close()); err != nil { // the first error; the file is closed in any case
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// pgpassFields splits a pgpass line on its unescaped colons and unescapes each field.
func pgpassFields(line string) []string {
	var fields []string
	var b strings.Builder
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == '\\' && i+1 < len(line):
			i++
			b.WriteByte(line[i])
		case c == ':':
			fields = append(fields, b.String())
			b.Reset()
		default:
			b.WriteByte(c)
		}
	}
	return append(fields, b.String())
}
