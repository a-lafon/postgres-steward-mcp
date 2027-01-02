-- Role, replica and slot counts and lag, with one row per inactive slot (or one row with a NULL slot).
-- On a replica, lag is 0 when receive and replay positions are equal. On a primary, it is that of the replica furthest
-- behind: pg_basebackup and pg_receivewal, which replay nothing, are not replicas, and the lag shown for them only grows. A
-- role that may not read the details counts them all. The receiver state is read apart, by wal_receiver.sql, on a replica
-- only: Aurora refuses pg_stat_wal_receiver, and the slots must still be shown.
WITH st AS (
    SELECT
        pg_is_in_recovery() AS replica,
        (SELECT count(*) FROM pg_stat_replication WHERE state IS NULL OR replay_lsn IS NOT NULL) AS replicas,
        (SELECT count(*) FROM pg_replication_slots) AS slots,
        CASE
            WHEN NOT pg_is_in_recovery() THEN (SELECT EXTRACT(EPOCH FROM max(replay_lag)) FROM pg_stat_replication WHERE replay_lsn IS NOT NULL)
            WHEN pg_last_wal_receive_lsn() = pg_last_wal_replay_lsn() THEN 0
            ELSE EXTRACT(EPOCH FROM now() - pg_last_xact_replay_timestamp())
        END::float8 AS lag,
        EXTRACT(EPOCH FROM current_setting('recovery_min_apply_delay')::interval)::float8 AS delay
)
SELECT st.replica, st.replicas, st.slots, st.lag, st.delay,
    s.slot_name, s.slot_type, s.database
FROM st
LEFT JOIN pg_replication_slots s ON NOT s.active
ORDER BY s.slot_name
