package httpx

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/server"
	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testmcp"
)

// answer is the tool of a test server: it takes an integer n.
type answer func(ctx context.Context, d *db.DB, n int) (string, error)

// start runs Serve with the tool "t" on a port the system gives, until ctx is canceled or the test ends. It returns the
// URL of the server and what it logged when it started.
func start(ctx context.Context, t *testing.T, tool answer, args ...string) (url, log string) {
	t.Helper()
	reg := testmcp.New(t, func(r *server.Registry) {
		r.Add(server.Tool{Group: "schema", Name: "t", Schema: `{"type":"object"}`,
			Handler: server.Handle(func(ctx context.Context, in struct{ N int }) (string, error) { return tool(ctx, r.DB(), in.N) })})
	}, args...).Reg
	reg.Config().Port = 0
	logs := test.Log(t)
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, reg.Config(), reg) }()
	t.Cleanup(func() { test.NoErr(t, <-done) })
	listening := regexp.MustCompile(`http://127\.0\.0\.1:\d+`)
	test.Eventually(t, "the server to listen", func() bool { return listening.MatchString(logs.String()) })
	return listening.FindString(logs.String()), logs.String()
}

// asHost sends each request with this Host header, or with the one of its URL when it is "". Each request has its own
// connection: a spare one that never sent anything would hold the shutdown for 5 seconds.
type asHost string

func (h asHost) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Host = string(h)
	return (&http.Transport{DisableKeepAlives: true}).RoundTrip(r)
}

// connect returns an MCP client of the server at endpoint, whose requests go through asHost(host).
func connect(t *testing.T, endpoint, host string) *testmcp.Client {
	t.Helper()
	hc := &http.Client{Transport: asHost(host)}
	var tr mcp.Transport = &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: hc, DisableStandaloneSSE: true}
	if strings.HasSuffix(endpoint, "/sse") {
		tr = &mcp.SSEClientTransport{Endpoint: endpoint, HTTPClient: hc}
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(context.Background(), tr, nil)
	test.NoErr(t, err)
	t.Cleanup(func() { _ = cs.Close() })
	return &testmcp.Client{Session: cs}
}

// Both transports serve the tools behind the guard, and nothing elsewhere. The SDK has a Host check of its own, which
// would refuse on a loopback connection what --allowed-hosts lets through: it is off.
func TestTransports(t *testing.T) {
	const text = "a,b\n1,\"<é> & \\n\"\n"
	for _, tt := range []struct{ transport, path, warning string }{
		{"streamable-http", "/mcp", ""},
		{"sse", "/sse", "WARNING: the sse transport is deprecated; use --transport=streamable-http\n"},
	} {
		t.Run(tt.transport, func(t *testing.T) {
			url, log := start(t.Context(), t, func(context.Context, *db.DB, int) (string, error) { return text, nil },
				"--transport="+tt.transport, "--allowed-hosts=db-mcp.internal", testmcp.NoDB)
			test.Equal(t, log, tt.warning+"listening on "+url+tt.path+"\n")
			for _, host := range []string{"", "db-mcp.internal:1234"} {
				test.Equal(t, connect(t, url+tt.path, host).OK(t, "t", nil), text)
			}
			status := func(path, host, origin string) int {
				req, err := http.NewRequest("GET", url+path, nil)
				test.NoErr(t, err)
				req.Header["Origin"] = strings.Fields(origin)
				res, err := asHost(host).RoundTrip(req)
				test.NoErr(t, err)
				test.NoErr(t, res.Body.Close())
				return res.StatusCode
			}
			test.Equal(t, status(tt.path, "evil.example", ""), 403, "foreign Host")
			test.Equal(t, status(tt.path, "", "https://evil.example"), 403, "foreign Origin")
			test.Equal(t, status("/other", "", ""), 404, "unknown path")
		})
	}
}

// The tool stops the server, as the signal handler does, and answers once the server accepts no connection.
func TestShutdownLetsInFlightCallFinish(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	var url string
	url, _ = start(ctx, t, func(context.Context, *db.DB, int) (string, error) {
		stop()
		test.Eventually(t, "the server to close its port", func() bool {
			_, err := http.Get(url)
			return err != nil
		})
		return "answered", nil
	}, "--transport=streamable-http", testmcp.NoDB)
	test.Equal(t, connect(t, url+"/mcp", "").OK(t, "t", nil), "answered")
}
