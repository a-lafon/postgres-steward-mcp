// Package server owns the MCP plumbing shared by every tool: the registry, argument decoding, result and
// error conversion, annotations, the function policy and the per-call log line.
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/a-lafon/postgres-steward-mcp/internal/config"
	"github.com/a-lafon/postgres-steward-mcp/internal/db"
	"github.com/a-lafon/postgres-steward-mcp/internal/format"
	"github.com/a-lafon/postgres-steward-mcp/internal/safesql"
)

// Tool is one MCP tool, registered with Registry.Add.
type Tool struct {
	Group       string // schema|query|explain|stats|health|index|locks
	Name        string
	Title       string // the annotation title
	Description string
	Schema      string // the input schema, as JSON; an array declares its items, or some clients refuse the tool
	Writes      bool   // true only for execute_sql in unrestricted mode
	Handler     Handler
}

// Handler answers a call with the text of the result, or with an error that becomes the text of a failed call.
type Handler func(ctx context.Context, args json.RawMessage) (string, error)

// Handle returns the Handler that decodes the arguments into an In, refusing unknown fields, and calls h. Missing or
// null arguments read as {}.
func Handle[In any](h func(ctx context.Context, in In) (string, error)) Handler {
	return func(ctx context.Context, args json.RawMessage) (string, error) {
		var in In
		dec := json.NewDecoder(bytes.NewReader(args))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil && !errors.Is(err, io.EOF) {
			return "", fmt.Errorf("invalid arguments: %s", strings.TrimPrefix(err.Error(), "json: "))
		}
		return h(ctx, in)
	}
}

// Registry holds the MCP server and the tools that the enabled groups let through.
type Registry struct {
	srv *mcp.Server
	cfg *config.Config
	d   *db.DB
	// role is the login role of the connection, named in the hint of a privilege error.
	role string
	// names holds the tools given to Add, whether or not their group is enabled.
	names map[string]bool

	policyOnce sync.Once
	policy     *safesql.Policy
}

// New builds the MCP server (name, version, instructions) and an empty registry.
func New(cfg *config.Config, d *db.DB, version string) *Registry {
	mode := "restricted (read-only)"
	if cfg.AccessMode == config.Unrestricted {
		mode = "unrestricted (read-write)"
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "postgres-steward-mcp", Version: version},
		&mcp.ServerOptions{Instructions: instructions(mode)})
	return &Registry{srv: srv, cfg: cfg, d: d, role: cfg.User(), names: map[string]bool{}}
}

func instructions(mode string) string {
	return "PostgreSQL tools for one database. Access mode: " + mode + ".\n" +
		"Tabular results are CSV with a header row; NULL is \\N. In values, \\n \\r \\t are control characters and \\\\ is a backslash.\n" +
		"A tsvector is shown as [tsvector: <n> lexemes] and a vector (pgvector) as [vector: <n> dims]; select col::text to read it.\n" +
		"The last line starts with \"--\" and reports row count, truncation and timing.\n" +
		"If a result is truncated, refine the query (WHERE, LIMIT, aggregates) rather than asking for more rows.\n" +
		"A long cell is cut and ends with …[+<n> chars]; execute_sql takes max_cell to read more of it.\n" +
		"When a column holds jsonb or long text, pass max_cell on the first call: reading the same row twice costs more than one wider call."
}

// MCP returns the MCP server that transports serve.
func (r *Registry) MCP() *mcp.Server { return r.srv }

// DB returns the database handle shared by the tools.
func (r *Registry) DB() *db.DB { return r.d }

// Config returns the process configuration.
func (r *Registry) Config() *config.Config { return r.cfg }

// Policy returns the function policy of --allow-function and --deny-function, built at the first call, which also
// logs its warnings in restricted mode and starts the parser. query, explain and indexadv ask
// for it when they register, whether or not --tools keeps their tools.
func (r *Registry) Policy() *safesql.Policy {
	r.policyOnce.Do(func() {
		p, err := safesql.NewPolicy(r.cfg.AllowFunctions, r.cfg.DenyFunctions)
		if err != nil {
			// config.Parse validates the patterns, so this is a programming error.
			panic(fmt.Sprintf("server: build function policy: %v", err))
		}
		if r.cfg.AccessMode == config.Restricted {
			seen := map[string]bool{} // a pattern given twice warns once
			for _, w := range p.Warnings() {
				if !seen[w] {
					log.Print(w)
				}
				seen[w] = true
			}
		}
		safesql.Warm()
		r.policy = p
	})
	return r.policy
}

// Add registers t unless its group is disabled by --tools. The SDK would replace a tool of the same name without a
// word: that is a programming error, and a panic.
func (r *Registry) Add(t Tool) {
	if r.names[t.Name] {
		panic(fmt.Sprintf("server: tool %q registered twice", t.Name))
	}
	r.names[t.Name] = true
	if !r.cfg.ToolEnabled(t.Group) {
		return
	}
	r.srv.AddTool(&mcp.Tool{
		Name:        t.Name,
		Description: t.Description,
		InputSchema: json.RawMessage(t.Schema),
		Annotations: &mcp.ToolAnnotations{Title: t.Title, ReadOnlyHint: !t.Writes, DestructiveHint: &t.Writes, OpenWorldHint: new(false)},
	}, r.handler(t.Name, t.Handler))
}

// handler converts the text-or-error handler into an MCP handler and logs the call.
func (r *Registry) handler(name string, h Handler) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		start := time.Now()
		text, err := h(ctx, req.Params.Arguments)
		ms := time.Since(start).Milliseconds()
		if err != nil {
			log.Printf("call tool=%s ms=%d status=%s", name, ms, failure(err))
			text = format.Error(err, r.role)
		} else {
			log.Printf("call tool=%s ms=%d status=ok bytes=%d", name, ms, len(text))
		}
		return &mcp.CallToolResult{IsError: err != nil, Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
	}
}

// maxRule holds the longest rule and a schema-qualified name, two identifiers of 63 bytes.
const maxRule = 150

// failure is the status of a failed call in the log: "refused rule=<rule>" when restricted mode refused the
// statement, "error" otherwise, with the SQLSTATE of a PostgreSQL error.
func failure(err error) string {
	if refusal, ok := errors.AsType[safesql.Refusal](err); ok {
		// The client may have written the end of the rule: quoted, a line break in it cannot forge a log line.
		rule := format.Shorten(refusal.Rule(), maxRule)
		if strings.ContainsFunc(rule, func(r rune) bool { return r <= ' ' || r == '"' || r == '=' || r > '~' }) {
			rule = strconv.Quote(rule)
		}
		return "refused rule=" + rule
	}
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok {
		return "error sqlstate=" + pe.Code
	}
	return "error"
}
