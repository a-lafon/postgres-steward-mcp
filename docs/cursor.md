---
title: Postgres MCP server for Cursor, VS Code and Claude Desktop
description: The JSON entry that connects Cursor, VS Code or Claude Desktop to a PostgreSQL database through a read-only MCP server, and where to put it.
---

# Postgres MCP server for Cursor, VS Code and Claude Desktop

These clients read their MCP servers from a JSON file. One command checks the database, stores the password outside that file and prints the entry to paste:

```sh
npx -y postgres-steward-mcp setup --print
```

Give it [a role that can only read](../read-only-role/), not the user of your application. On Supabase, [the address and the role take a few more lines](../supabase-read-only/).

## Cursor

In `~/.cursor/mcp.json`, or `.cursor/mcp.json` for one project:

```json
{
  "mcpServers": {
    "postgres": {
      "command": "npx",
      "args": ["-y", "postgres-steward-mcp"],
      "env": { "DATABASE_URI": "postgres://steward_observer@localhost:5432/app" }
    }
  }
}
```

`cursor-agent mcp list` shows it with the Cursor CLI.

## VS Code

In `.vscode/mcp.json`. The key is `servers`:

```json
{
  "servers": {
    "postgres": {
      "type": "stdio",
      "command": "npx",
      "args": ["-y", "postgres-steward-mcp"],
      "env": { "DATABASE_URI": "postgres://steward_observer@localhost:5432/app" }
    }
  }
}
```

## Claude Desktop

Put the same entry as Cursor in `claude_desktop_config.json`, in `~/Library/Application Support/Claude/` on macOS and `%APPDATA%\Claude\` on Windows. Then quit Claude Desktop completely and start it again.

## The four skills

Cursor and VS Code also read agent skills. [Ours](../postgres-skills/) tell the agent how to work on a slow query, an index audit, an incident or the review of a migration:

```sh
npx skills add a-lafon/postgres-steward-mcp
```

## Where the password goes

None of these entries holds one. The server reads it from `~/.pgpass`, as `psql` does: one line per database, `host:port:database:user:password`, in a file only you can read (`chmod 600 ~/.pgpass`). `setup` writes that line for you. A project file such as `.cursor/mcp.json` can then be committed.

Another client? If it starts MCP servers with a command, the Cursor entry is most likely the right one. [Claude Code](../claude-code/) and [Codex](../codex/) have their own page.
