package main

// usage is printed by --help and -h: the flags and defaults of the README flag table.
const usage = `Usage: postgres-steward-mcp [flags] [DATABASE_URI]
       postgres-steward-mcp setup [flags] [DATABASE_URI]   register the server and the skills with your AI clients (setup --help)
       postgres-steward-mcp role [flags]                   print the SQL script that creates the role of the server (role --help)
       postgres-steward-mcp check [flags] [DATABASE_URI]   print what the role can do, the slow queries and the missing indexes (check --help)

MCP server for one PostgreSQL database. The URI can also be set in DATABASE_URI.
Flags can come before or after the URI, as --name=value or --name value.

Flags:
  --access-mode        restricted | unrestricted (default restricted)
  --transport          stdio | streamable-http | sse (default stdio)
  --tools              comma list of schema, query, explain, stats, health, index, locks, or all (default all)
  --max-rows           default row limit of a result, at least 1 (default 100)
  --max-rows-limit     highest max_rows a client may ask for (default 1000)
  --max-bytes          size cap of one tool result in bytes, at least 1024 (default 32768)
  --max-cell           longest cell in characters before it is shortened, at least 16 (default 200)
  --max-cell-limit     highest max_cell a client may ask for (default 10000)
  --statement-timeout  server-side timeout of every statement, a Go duration above 0; a lower statement_timeout of the role or the database wins (default 30s)
  --allow-function     function name or pattern to allow in restricted mode; repeatable
  --deny-function      function name or pattern to refuse in restricted mode; repeatable
  --password-command   shell command that prints the password, run for each new connection: temporary passwords such as RDS IAM tokens; the URI must require TLS
  --require-observer   connect at startup and refuse to start when the role can read a table or view (default false)
  --host               HTTP transports: address to bind (default 127.0.0.1)
  --port               HTTP transports: port to listen on (default 8000)
  --allow-remote       HTTP transports: allow binding a non-loopback address (default false)
  --allowed-hosts      HTTP transports: extra Host values to accept, comma list
  --allowed-origins    HTTP transports: extra Origin values to accept, comma list
  --sse-host           alias of --host
  --sse-port           alias of --port
  --version            print the version and exit
  -h, --help           print this help and exit
`

// checkUsage is printed by check --help.
const checkUsage = `Usage: postgres-steward-mcp check [flags] [DATABASE_URI]

Checks a database from a terminal, without an AI client. It prints:
  1. what the role of the URI can read and write
  2. the health of the database
  3. the three queries that took the most time
  4. the indexes that would make the frequent slow queries faster

It changes nothing in the database, and sends nothing anywhere else. Parts 3 and 4 need the extension
pg_stat_statements, and part 4 also needs hypopg: without them, the part says what to install.

The URI can also be set in DATABASE_URI. The flags are those of the server (postgres-steward-mcp --help);
--tools and the flags of the HTTP transports have no effect here.

Exit status: 0 when the checks ran, whatever they found, 1 when the database did not answer, 2 on a wrong command line.
`
