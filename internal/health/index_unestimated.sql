-- Btree indexes of user tables, of at least $1 bytes: how many there are, and how many index_bloat.sql leaves out
-- because a key column has no row in pg_stats. Either the role may not read that column's statistics (pg_stats shows
-- a column only to a role that may select it, and hides a table under row-level security), or the table has no
-- statistics for it. An index with an expression in its keys is counted apart: its width is not in pg_stats of the
-- table.
WITH large AS (
    SELECT x.indexrelid, x.indrelid, x.indkey, x.indexprs IS NOT NULL AS expression, st.schemaname, st.relname
    FROM pg_stat_user_indexes st
    JOIN pg_index x ON x.indexrelid = st.indexrelid
    JOIN pg_class ic ON ic.oid = x.indexrelid
    JOIN pg_am am ON am.oid = ic.relam
    WHERE am.amname = 'btree' AND pg_relation_size(x.indexrelid) >= $1::bigint
)
SELECT
    (SELECT count(*) FROM large) AS large,
    count(*) FILTER (WHERE NOT readable) AS unreadable,
    count(*) FILTER (WHERE readable) AS unanalysed,
    current_user::text AS role,
    (SELECT count(*) FROM large WHERE expression) AS expression
FROM (
    SELECT bool_and(has_column_privilege(t.oid, a.attnum, 'SELECT')
        AND (NOT t.relrowsecurity OR NOT row_security_active(t.oid))) AS readable
    FROM large l
    JOIN pg_class t ON t.oid = l.indrelid
    JOIN pg_attribute a ON a.attrelid = l.indrelid AND a.attnum = ANY (l.indkey) AND a.attnum > 0
    WHERE NOT l.expression
    GROUP BY l.indexrelid
    HAVING NOT bool_and(EXISTS (
        SELECT FROM pg_stats s WHERE s.schemaname = l.schemaname AND s.tablename = l.relname AND s.attname = a.attname))
) u
