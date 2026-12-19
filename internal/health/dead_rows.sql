-- User tables with many dead rows. $1 is the minimum dead rows, $2 the minimum dead share of all rows.
-- The share is compared by multiplication, so an empty table cannot divide by zero.
-- Live rows are the larger of n_live_tup and reltuples - n_dead_tup: n_live_tup restarts from zero with the
-- statistics, while reltuples keeps the size seen by the last VACUUM or ANALYZE, deleted rows included until the next
-- one (-1 when never seen, which leaves n_live_tup).
SELECT
    st.schemaname AS schema,
    st.relname AS table,
    st.n_dead_tup AS dead,
    l.live,
    greatest(st.last_vacuum, st.last_autovacuum) AS last_vacuum,
    -- start of the window the vacuum times cover, as in unused_indexes.sql
    w.since
FROM pg_stat_user_tables st
JOIN pg_class c ON c.oid = st.relid
CROSS JOIN LATERAL (SELECT greatest(st.n_live_tup, c.reltuples::bigint - st.n_dead_tup) AS live) l
CROSS JOIN (SELECT coalesce((SELECT stats_reset FROM pg_stat_database WHERE datname = current_database()),
                            pg_postmaster_start_time()) AS since) w
WHERE st.n_dead_tup >= $1::bigint
    AND st.n_dead_tup::float8 >= $2::float8 * (l.live + st.n_dead_tup)::float8
ORDER BY st.n_dead_tup DESC, st.schemaname, st.relname
