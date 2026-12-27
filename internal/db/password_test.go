package db

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

func TestPasswordCommandRefusals(t *testing.T) {
	for refusal, uris := range map[string][]string{
		"": {
			"postgres://u@h/db?sslmode=require", "postgres://u@h/db?sslmode=verify-full", "postgres://u:@h/db?sslmode=require",
			"host=h user=u sslmode=require sslpassword=x", "postgres://u@h,h2/db?sslmode=require",
		},
		"the connection must require TLS": {
			"postgres://u@h/db", "postgres://u@h/db?sslmode=prefer", "postgres://u@h/db?sslmode=allow", "postgres://u@h/db?sslmode=disable",
			"postgres://u@/db?host=/tmp&sslmode=require",
		},
		"the database URI holds a password too": {
			"postgres://u:p@h/db?sslmode=require", "postgresql://u:p@h:5432,h2:5432/db?sslmode=require",
			"postgres://u@h/db?sslmode=require&password=p", "host=h user=u password = p sslmode=require",
		},
	} {
		for _, uri := range uris {
			d, err := newDB(t, "--password-command=echo x", uri)
			if refusal != "" {
				test.Err(t, err, "--password-command: "+refusal)
				continue
			}
			test.NoErr(t, err)
			test.Equal(t, d.pool.Config().BeforeConnect != nil, true, "the command is in place for ", uri)
		}
	}
	// Without the flag, nothing changes.
	test.Equal(t, open(t, "postgres://u:p@h/db").pool.Config().BeforeConnect == nil, true)
}

// The client sees the error: it holds nothing that the command wrote.
func TestRunPasswordCommand(t *testing.T) {
	const notAlone = "the password command must print the password alone, on one line"
	type result struct{ password, err, log string }
	for command, want := range map[string]result{
		"echo tok": {password: "tok"},
		`printf '{"t":"a b"}\r\n' | sed 's/.*:"\(.*\)".*/\1/'`: {password: "a b"}, // quotes and a pipe, as in a terminal
		"echo careful >&2; echo tok":                           {password: "tok", log: "password command: careful\n"},
		"echo hidden; echo reason >&2; exit 3": {log: "password command: reason\n",
			err: "the password command failed (exit status 3); what it wrote on stderr is in the log of the server"},
		"true":                {err: notAlone},
		"echo '{'; echo '}'":  {err: notAlone},
		"cat; echo tok":       {password: "tok"}, // the input of the server is not read
		"printf 'tok\\rmore'": {err: notAlone},
	} {
		logs := test.Log(t)
		password, err := runPasswordCommand(context.Background(), command)
		got := result{password: password, log: logs.String()}
		if err != nil {
			got.err = err.Error()
		}
		test.Equal(t, got, want, command)
	}
}

// The shell dies at the timeout, but not the sleep it started, which holds the output open.
func TestPasswordCommandTimeout(t *testing.T) {
	test.Swap(t, &passwordTimeout, 100*time.Millisecond)
	start := time.Now()
	_, err := runPasswordCommand(context.Background(), "sleep 5 | cat")
	test.Equal(t, fmt.Sprint(err), "the password command did not end within 100ms")
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %v", d)
	}
}
