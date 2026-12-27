package query

import (
	"github.com/a-lafon/postgres-steward-mcp/internal/config"
	"github.com/a-lafon/postgres-steward-mcp/internal/format"
)

// render turns res into the tool text: a CSV table with its footer, or the command-tag footer.
func render(res result, cfg *config.Config, lim limits) (string, error) {
	if len(res.Columns) == 0 {
		return format.RenderTag(res.Tag, res.Elapsed), nil
	}
	res.Limit, res.CellLimit = lim.rows, cfg.MaxCellLimit
	return format.Render(res.Table, lim.bytes, lim.cell, res.Elapsed)
}
