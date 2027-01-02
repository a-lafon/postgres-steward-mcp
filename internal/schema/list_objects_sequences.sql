-- $1 schema name, $2 row limit. last_value is NULL before the first nextval or without privilege. The range is cut down
-- to that of the owning column when it is smallint or integer, as in the sequence check of analyze_db_health.
SELECT s.sequencename::text AS name, s.data_type::text, s.last_value,
       greatest(s.min_value, CASE o.atttypid WHEN 'int2'::regtype THEN -32768 WHEN 'int4'::regtype THEN -2147483648 END) AS min_value,
       least(s.max_value, CASE o.atttypid WHEN 'int2'::regtype THEN 32767 WHEN 'int4'::regtype THEN 2147483647 END) AS max_value,
       s.increment_by
FROM pg_sequences s
LEFT JOIN LATERAL (
    SELECT a.atttypid
    FROM pg_class c
    JOIN pg_namespace n ON n.oid = c.relnamespace
    JOIN pg_depend d ON d.classid = 'pg_class'::regclass AND d.objid = c.oid
    JOIN pg_attribute a ON a.attrelid = d.refobjid AND a.attnum = d.refobjsubid
    WHERE n.nspname = s.schemaname AND c.relname = s.sequencename
      AND d.refclassid = 'pg_class'::regclass AND d.refobjsubid > 0 AND d.deptype IN ('a', 'i')
    LIMIT 1
) o ON true
WHERE s.schemaname = $1
ORDER BY s.sequencename COLLATE "C"
LIMIT $2
