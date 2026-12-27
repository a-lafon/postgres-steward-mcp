package httpx

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

// ask posts a body of size bytes through g and returns the whole answer: status, headers and text. Behind g, a request
// that passes is answered with the size of its body.
func ask(g *guard, host, origins string, size int) string {
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(strings.Repeat("x", size)))
	req.Host, req.Header["Origin"] = host, strings.Fields(origins)
	rec := httptest.NewRecorder()
	g.wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		_, _ = fmt.Fprintf(w, "read %d bytes", n)
	})).ServeHTTP(rec, req)
	return fmt.Sprintln(rec.Code, rec.Header()) + rec.Body.String()
}

func TestGuard(t *testing.T) {
	local := newGuard("127.0.0.1", "8000", nil, nil)
	lan := newGuard("192.168.1.5", "8000", []string{"Db-Mcp.internal", "a.internal:9000"}, []string{"https://App.example"})
	everywhere := newGuard("0.0.0.0", "8000", nil, nil)
	long := strings.Repeat("h", 500)
	const (
		passed = "200 map[Content-Type:[text/plain; charset=utf-8]]\nread "
		plain  = " map[Content-Type:[text/plain; charset=utf-8] X-Content-Type-Options:[nosniff]]\n"
	)
	for _, tt := range []struct {
		g                      *guard
		host, origins, refused string // refused is what the refusal names, "" when the request must pass
	}{
		{local, "localhost:8000", "", ""},
		{local, "127.0.0.1:8000", "", ""},
		{local, "[::1]:8000", "", ""},
		{local, "LocalHost:8000", "", ""},
		{local, "evil.example:8000", "", `Host "evil.example:8000"`},
		{local, "localhost:9999", "", `Host "localhost:9999"`},
		{local, "localhost", "", `Host "localhost"`},
		{local, long, "", `Host "` + long[:200] + `"`},
		{everywhere, "0.0.0.0:8000", "", `Host "0.0.0.0:8000"`},
		{lan, "192.168.1.5:8000", "", ""},
		{lan, "db-mcp.internal:8000", "", ""},
		{lan, "DB-MCP.internal:1234", "", ""}, // allowed without a port: on any port
		{lan, "a.internal:9000", "", ""},
		{lan, "a.internal:9001", "", `Host "a.internal:9001"`},
		{local, "localhost:8000", "http://localhost:8000", ""},
		{local, "localhost:8000", "http://localhost:1", `Origin "http://localhost:1"`},
		{local, "localhost:8000", "null", `Origin "null"`},
		{local, "localhost:8000", "http://localhost:8000 https://evil.example", `Origin "https://evil.example"`},
		{lan, "localhost:8000", "https://app.example", ""},
	} {
		logs := test.Log(t)
		want, line := passed+"0 bytes", ""
		if tt.refused != "" {
			want = "403" + plain + "forbidden: " + tt.refused + " is not allowed"
			line = "refused request: " + tt.refused + " is not allowed\n"
		}
		test.Equal(t, ask(tt.g, tt.host, tt.origins, 0), want, tt.host, " ", tt.origins)
		test.Equal(t, logs.String(), line, tt.host, " ", tt.origins)
	}
	test.Equal(t, ask(local, "localhost:8000", "", 1<<20), passed+"1048576 bytes")
	test.Equal(t, ask(local, "localhost:8000", "", 1<<20+1), "413"+plain+"request body too large\n")
}
