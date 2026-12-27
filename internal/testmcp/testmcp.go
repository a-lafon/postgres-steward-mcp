// Package testmcp runs the tools of a package behind an in-memory MCP client, for its tests.
package testmcp

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/a-lafon/postgres-steward-mcp/internal/config"
	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/server"
	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

// NoDB is a database URI for a server whose tools are never called.
const NoDB = "postgres://u@localhost:1/d"

// Config parses a command line, flags and database URI, with an empty environment.
func Config(t testing.TB, args ...string) *config.Config {
	t.Helper()
	cfg, err := config.Parse(args, func(string) string { return "" })
	test.NoErr(t, err)
	return cfg
}

// Client is an MCP client connected to a server.
type Client struct {
	Reg *server.Registry
	// Session is for what the methods below do not cover.
	Session *mcp.ClientSession
}

// New starts a server with the command line args, which holds the tools of register, and connects a client to it. It
// opens no connection to the database: the first call does.
func New(t testing.TB, register func(*server.Registry), args ...string) *Client {
	t.Helper()
	cfg := Config(t, args...)
	d, err := db.New(cfg)
	test.NoErr(t, err)
	t.Cleanup(d.Close)
	reg := server.New(cfg, d, "test")
	register(reg)

	ctx := context.Background()
	st, ct := mcp.NewInMemoryTransports()
	ss, err := reg.MCP().Connect(ctx, st, nil)
	test.NoErr(t, err)
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	test.NoErr(t, err)
	t.Cleanup(func() { _ = cs.Close() })
	return &Client{Reg: reg, Session: cs}
}

// Tools returns the tools the server lists.
func (c *Client) Tools(t testing.TB) []*mcp.Tool {
	t.Helper()
	res, err := c.Session.ListTools(context.Background(), nil)
	test.NoErr(t, err)
	return res.Tools
}

// Call calls tool and returns its text, the whole content of a result, and whether it is an error. args is the text of
// a JSON object, or a value that marshals to one.
func (c *Client) Call(t testing.TB, tool string, args any) (text string, isErr bool) {
	t.Helper()
	if s, ok := args.(string); ok {
		args = json.RawMessage(s)
	}
	res, err := c.Session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	test.NoErr(t, err)
	if len(res.Content) != 1 || res.StructuredContent != nil {
		t.Fatalf("%s %v returned %d contents and structured content %v, want one text", tool, args, len(res.Content), res.StructuredContent)
	}
	return res.Content[0].(*mcp.TextContent).Text, res.IsError
}

// OK is Call for a call that must succeed.
func (c *Client) OK(t testing.TB, tool string, args any) string {
	t.Helper()
	text, isErr := c.Call(t, tool, args)
	if isErr {
		t.Fatalf("%s %v failed: %s", tool, args, text)
	}
	return text
}

// Fails is Call for a call that must return an error.
func (c *Client) Fails(t testing.TB, tool string, args any) string {
	t.Helper()
	text, isErr := c.Call(t, tool, args)
	if !isErr {
		t.Fatalf("%s %v succeeded: %s", tool, args, text)
	}
	return text
}
