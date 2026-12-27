#!/usr/bin/env bash
# Usage: examples/slow-queries/demo.sh up | bench | down
#   up     start PostgreSQL in Docker, load the made-up shop, create the read-only role, run the workload
#   bench  create the index analyze_workload_indexes recommends and time the same workload before and after
#   down   remove the container
# STEWARD is the server's command (default: npx -y postgres-steward-mcp), PG_MAJOR the PostgreSQL version (default 17).
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
name="steward-slow-queries"
uri=postgres://steward_observer:demo@127.0.0.1:15432/shop
read -ra steward <<<"${STEWARD:-npx -y postgres-steward-mcp}"

psql() { docker exec -i "$name" psql -X -q -v ON_ERROR_STOP=1 -U postgres -d shop "$@"; }

# 60 visits, 4 at a time: a login, then the "My orders" page. analyze_workload_indexes looks at the statements called at
# least 50 times.
workload() {
  docker exec -i "$name" pgbench -n -r -c 4 -t 15 --random-seed=42 -f /dev/stdin -U postgres shop <"$here/workload.pgbench" 2> >(grep -v 'random seed' >&2)
}

up() {
  docker build -q --build-arg PG_MAJOR="${PG_MAJOR:-17}" -t "$name" "$here/../../testdata/docker" >/dev/null
  docker run -d --name "$name" -p 127.0.0.1:15432:5432 -e POSTGRES_PASSWORD=demo -e POSTGRES_DB=shop \
    "$name" postgres -c shared_preload_libraries=pg_stat_statements >/dev/null
  # Over TCP: during init the entrypoint's temporary server listens on the Unix socket only.
  until docker exec "$name" pg_isready -q -h 127.0.0.1 -U postgres -d shop; do sleep 1; done
  psql <"$here/schema.sql"
  # shop.customers stays closed: the agent never reads an email address.
  "${steward[@]}" role --table shop.orders | psql
  psql -c "ALTER ROLE steward_observer PASSWORD 'demo'"
  workload >/dev/null
  echo "ready: $uri"
}

# recommend prints the result of analyze_workload_indexes, called over stdio as an MCP client does.
recommend() {
  local dir pid
  dir=$(mktemp -d)
  mkfifo "$dir/in"
  DATABASE_URI=$uri "${steward[@]}" <"$dir/in" >"$dir/out" 2>"$dir/err" &
  pid=$!
  exec 3>"$dir/in"
  printf '%s\n' \
    '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"demo","version":"0"}}}' \
    '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
    '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"analyze_workload_indexes","arguments":{}}}' >&3
  until grep -q '"id":2' "$dir/out"; do
    kill -0 "$pid" 2>/dev/null || { cat "$dir/err" >&2; return 1; }
    sleep 0.2
  done
  exec 3>&-
  jq -r 'select(.id == 2) | .result.content[].text' "$dir/out"
  rm -rf "$dir"
}

bench() {
  local advice ddl
  psql -At -c 'SELECT version()'
  advice=$(recommend)
  printf '\n== analyze_workload_indexes\n%s\n' "$advice"
  ddl=$(grep -oE 'CREATE INDEX[^;]*;' <<<"$advice") || { echo "no index recommended: run down, then up" >&2; exit 1; }
  printf '\n== before\n'
  workload | sed -n '/^statement latencies/,$p'
  psql <<<"$ddl"
  printf '\n== after\n'
  workload | sed -n '/^statement latencies/,$p'
}

case "${1:-}" in
  up) up ;;
  bench) bench ;;
  down) docker rm -fv "$name" >/dev/null ;;
  *) sed -n '2,6s/^# //p' "$0" >&2; exit 2 ;;
esac
