package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"strings"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/a-lafon/postgres-steward-mcp/internal/config"
	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/format"
	"github.com/a-lafon/postgres-steward-mcp/internal/server"
)

// checkParts are the tools that check calls after the audit of the role, in the order it prints them.
var checkParts = []struct {
	title, tool string
	args        map[string]any
}{
	{"Health", "analyze_db_health", nil},
	{"Queries that took the most time", "get_top_queries", map[string]any{"sort_by": "total_time", "limit": 3}},
	{"Indexes that would help", "analyze_workload_indexes", nil},
}

// check prints what the role can do, then what the tools of checkParts answer, for a person without an MCP client.
func check(ctx context.Context, cfg *config.Config, d *db.DB, stdout, stderr io.Writer) int {
	var logged bytes.Buffer // every call and the audit log themselves: shown only when check fails
	log.SetOutput(&logged)
	fail := func(err error) int {
		log.SetOutput(stderr)
		_, _ = fmt.Fprintf(stderr, "%s%s\n", logged.Bytes(), format.Error(err, d.Role()))
		return 1
	}

	show := func(title, text string) { _, _ = fmt.Fprintf(stdout, "== %s\n%s\n", title, harmless(text)) }

	lines, writes, err := d.Audit(ctx)
	if err != nil {
		return fail(err)
	}
	if !writes {
		lines = append(lines, "role "+d.Role()+": writes to no table or view")
	}
	show("What this role can do", strings.Join(lines, "\n"))

	cfg.Tools = config.Groups // --tools chooses what an agent sees
	reg := server.New(cfg, d, version)
	registerTools(reg)
	serverEnd, clientEnd := mcp.NewInMemoryTransports()
	if _, err := reg.MCP().Connect(ctx, serverEnd, nil); err != nil {
		return fail(err)
	}
	client, err := mcp.NewClient(&mcp.Implementation{Name: "check", Version: version}, nil).Connect(ctx, clientEnd, nil)
	if err != nil {
		return fail(err)
	}
	for _, part := range checkParts {
		res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: part.tool, Arguments: part.args})
		if err != nil {
			return fail(err)
		}
		text := res.Content[0].(*mcp.TextContent).Text      // the registry answers with one text
		text, _, _ = strings.Cut(text, "\n-- Change limit") // advice on the arguments of the tool
		text = strings.TrimRight(text, "\n")
		if strings.Contains(text, "CREATE INDEX ") { // a person may paste it as it is
			text += "\n-- On a table in use, write CREATE INDEX CONCURRENTLY: a plain CREATE INDEX blocks the writes until it ends."
		}
		_, _ = fmt.Fprintln(stdout)
		show(part.title, text)
	}
	return 0
}

// harmless replaces the control characters of text, other than the ends of its lines, with U+FFFD: a name or a query of
// the database must not drive the terminal.
func harmless(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' {
			return unicode.ReplacementChar
		}
		return r
	}, text)
}
