package db

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

func TestPasswordCommandRefusals(t *testing.T) {
	const noTLS, twoPasswords = "must require TLS", "holds a password too"
	for _, tt := range []struct{ dsn, want string }{
		{"postgres://u@h/db?sslmode=require", ""},
		{"postgres://u@h/db?sslmode=verify-full", ""},
		{"postgres://u:@h/db?sslmode=require", ""},
		{"host=h user=u sslmode=require sslpassword=x", ""},
		{"postgres://u@h,h2/db?sslmode=require", ""},
		{"postgres://u@h/db", noTLS},
		{"postgres://u@h/db?sslmode=prefer", noTLS},
		{"postgres://u@h/db?sslmode=allow", noTLS},
		{"postgres://u@h/db?sslmode=disable", noTLS},
		{"postgres://u@/db?host=/tmp&sslmode=require", noTLS},
		{"postgres://u:p@h/db?sslmode=require", twoPasswords},
		{"postgresql://u:p@h:5432,h2:5432/db?sslmode=require", twoPasswords},
		{"postgres://u@h/db?sslmode=require&password=p", twoPasswords},
		{"host=h user=u password = p sslmode=require", twoPasswords},
	} {
		pc, _, err := poolConfig(testCfg(t, tt.dsn, "--password-command=echo x"))
		switch {
		case tt.want == "" && (err != nil || pc.BeforeConnect == nil):
			t.Errorf("%s: err = %v, want the command in place", tt.dsn, err)
		case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
			t.Errorf("%s: err = %v, want one saying %q", tt.dsn, err, tt.want)
		}
	}
	// Without the flag, nothing changes.
	if pc, _, err := poolConfig(testCfg(t, "postgres://u:p@h/db")); err != nil || pc.BeforeConnect != nil {
		t.Errorf("without --password-command: err = %v", err)
	}
}

func TestRunPasswordCommand(t *testing.T) {
	for _, tt := range []struct{ name, command, want, wantErr, wantLog string }{
		{name: "one line", command: "echo tok", want: "tok"},
		{name: "quotes and a pipe, as in a terminal", command: `printf '{"t":"a b"}\r\n' | sed 's/.*:"\(.*\)".*/\1/'`, want: "a b"},
		{name: "a warning beside the password", command: "echo careful >&2; echo tok", want: "tok", wantLog: "password command: careful\n"},
		{name: "failure", command: "echo hidden; echo reason >&2; exit 3", wantErr: "failed (exit status 3)", wantLog: "password command: reason\n"},
		{name: "nothing", command: "true", wantErr: "on one line"},
		{name: "more than the password", command: "echo '{'; echo '}'", wantErr: "on one line"},
		{name: "the input of the server is not read", command: "cat; echo tok", want: "tok"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			logs := test.Log(t)
			got, err := runPasswordCommand(context.Background(), tt.command)
			if got != tt.want || (err == nil) != (tt.wantErr == "") || err != nil && !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("got %q, %v; want %q, error %q", got, err, tt.want, tt.wantErr)
			}
			if err != nil && (strings.Contains(err.Error(), "hidden") || strings.Contains(err.Error(), "reason")) {
				t.Errorf("the error shows what the command wrote: %v", err)
			}
			if logs.String() != tt.wantLog {
				t.Errorf("log = %q, want %q", logs.String(), tt.wantLog)
			}
		})
	}
}

// The shell dies at the timeout, but not the sleep it started, which holds the output open.
func TestPasswordCommandTimeout(t *testing.T) {
	old := passwordTimeout
	passwordTimeout = 100 * time.Millisecond
	t.Cleanup(func() { passwordTimeout = old })
	start := time.Now()
	_, err := runPasswordCommand(context.Background(), "sleep 5 | cat")
	if err == nil || !strings.Contains(err.Error(), "did not end within 100ms") {
		t.Errorf("err = %v", err)
	}
	if el := time.Since(start); el > 3*time.Second {
		t.Errorf("took %v", el)
	}
}
