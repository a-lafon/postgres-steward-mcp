package db

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// passwordTimeout bounds one run of --password-command. A variable so that tests do not have to wait for it.
var passwordTimeout = 30 * time.Second

// usePasswordCommand makes every new connection of pc log in with what command prints, so that a password that
// expires (an RDS IAM token lasts 15 minutes) is renewed without a restart. It refuses a connection that may be in
// clear, and a second password in the URI.
func usePasswordCommand(pc *pgxpool.Config, dsn, command string) error {
	if uriPassword.MatchString(dsn) {
		return errors.New("--password-command: the database URI holds a password too: keep one of them")
	}
	if !requiresTLS(&pc.ConnConfig.Config) {
		return errors.New("--password-command: the connection must require TLS, or the password could travel in clear: " +
			"add sslmode=verify-full to the database URI, with sslrootcert for the certificate of the provider")
	}
	pc.BeforeConnect = func(ctx context.Context, cc *pgx.ConnConfig) error {
		password, err := runPasswordCommand(ctx, command)
		cc.Password = password
		return err
	}
	return nil
}

// requiresTLS reports whether every attempt of c is encrypted. sslmode=prefer, the default, and allow keep one in
// clear among the fallbacks.
func requiresTLS(c *pgconn.Config) bool {
	return c.TLSConfig != nil &&
		!slices.ContainsFunc(c.Fallbacks, func(f *pgconn.FallbackConfig) bool { return f.TLSConfig == nil })
}

// uriPassword finds a password in the database URI itself: user:password@, ?password= or the key=value form. The
// driver does not tell it from PGPASSWORD or the pgpass file, which the command replaces without a word.
var uriPassword = regexp.MustCompile(`^postgres(ql)?://[^/?#@:]*:[^/?#]+@|[?&]password=[^&]|(^|\s)password\s*=\s*\S`)

// runPasswordCommand returns the line that command prints. Its error is shown to the client, so it holds nothing the
// command wrote: that goes to the log of the server.
func runPasswordCommand(ctx context.Context, command string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, passwordTimeout)
	defer cancel()
	// Its standard input is empty: the one of the server carries the MCP protocol.
	cmd := shellCommand(ctx, command)
	// The timeout kills the shell, not what the shell started, which can hold the output open.
	cmd.WaitDelay = time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if msg := strings.TrimSpace(stderr.String()); msg != "" {
		log.Printf("password command: %s", msg)
	}
	password := strings.TrimRight(string(out), "\r\n")
	switch {
	case ctx.Err() != nil:
		return "", fmt.Errorf("the password command did not end within %s", passwordTimeout)
	case err != nil:
		return "", fmt.Errorf("the password command failed (%w); what it wrote on stderr is in the log of the server", err)
	case password == "" || strings.ContainsAny(password, "\r\n"):
		return "", errors.New("the password command must print the password alone, on one line")
	}
	return password, nil
}
