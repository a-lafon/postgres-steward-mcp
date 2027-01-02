-- Whether the WAL receiver of a replica is streaming from its primary, and whether someone paused the replay.
SELECT EXISTS (SELECT 1 FROM pg_stat_wal_receiver WHERE status = 'streaming'),
    CASE WHEN pg_is_in_recovery() THEN pg_is_wal_replay_paused() ELSE false END
