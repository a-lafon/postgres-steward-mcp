-- Cluster-wide counts of the client sessions, and how many of them the server takes from a role without special rights.
-- reserved_connections came with PostgreSQL 16.
-- Without pg_read_all_stats, the state of another role's session is NULL and its query text is masked: such a
-- session cannot be counted as idle in transaction, so it is counted apart. Its datid stays readable, and a
-- process without a database (checkpointer, walwriter, launchers) is not a client. backend_type is NULL too for a
-- session of another role: the few workers among them are then counted as clients.
SELECT
    count(*) AS total,
    current_setting('max_connections')::bigint - current_setting('superuser_reserved_connections')::bigint
        - coalesce(current_setting('reserved_connections', true), '0')::bigint AS usable,
    count(*) FILTER (WHERE state = 'idle in transaction') AS idle_in_transaction,
    count(*) FILTER (WHERE query = '<insufficient privilege>') AS hidden,
    current_user::text AS role
FROM pg_stat_activity
WHERE datid IS NOT NULL AND coalesce(backend_type, 'client backend') = 'client backend'
