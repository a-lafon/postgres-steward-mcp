//go:build integration

package setup

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/a-lafon/postgres-steward-mcp/internal/testpg"
)

// TestScramVerifierLogin creates a role from a verifier and logs in with the password, never sent to the server.
func TestScramVerifierLogin(t *testing.T) {
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, testpg.Admin(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(ctx) }) // after the DROP ROLE below, cleanups run last first

	password := newPassword()
	verifier, err := scramVerifier(password)
	if err != nil {
		t.Fatal(err)
	}
	role := "scram_" + strings.ToLower(newPassword())
	// The verifier holds only base64 characters, '$' and ':', none of which ends a literal.
	if _, err := admin.Exec(ctx, "CREATE ROLE "+role+" LOGIN PASSWORD '"+verifier+"'"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP ROLE "+role); err != nil {
			t.Error(err)
		}
	})

	var stored string
	if err := admin.QueryRow(ctx, "SELECT rolpassword FROM pg_authid WHERE rolname = $1", role).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != verifier {
		t.Errorf("rolpassword = %q, want the verifier sent, %q", stored, verifier)
	}

	u, err := url.Parse(testpg.Admin(t))
	if err != nil {
		t.Fatal(err)
	}
	login := func(pw string) error {
		u.User = url.UserPassword(role, pw)
		c, err := pgx.Connect(ctx, u.String())
		if err == nil {
			_ = c.Close(ctx)
		}
		return err
	}
	if err := login(password); err != nil {
		t.Errorf("login with the password: %v", err)
	}
	// The plain SQL way of the README: ALTER ROLE … PASSWORD '<verifier>' on a role that exists.
	old := password
	password = newPassword()
	if verifier, err = scramVerifier(password); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "ALTER ROLE "+role+" PASSWORD '"+verifier+"'"); err != nil {
		t.Fatal(err)
	}
	if err := login(password); err != nil {
		t.Errorf("login with the password of the verifier given to ALTER ROLE: %v", err)
	}
	if err := login(old); err == nil {
		t.Error("login with the password replaced by ALTER ROLE succeeded")
	}
	for name, pw := range map[string]string{"the verifier": verifier, "another password": newPassword()} {
		var pgErr *pgconn.PgError
		err := login(pw)
		switch {
		case err == nil:
			t.Errorf("login with %s succeeded: pg_hba.conf does not check passwords for this connection, so this test proves nothing", name)
		case !errors.As(err, &pgErr) || pgErr.Code != "28P01":
			t.Errorf("login with %s: %v, want SQLSTATE 28P01 (invalid_password)", name, err)
		}
	}
}
