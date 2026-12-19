-- Whether the WAL receiver of a replica is streaming from its primary.
SELECT EXISTS (SELECT 1 FROM pg_stat_wal_receiver WHERE status = 'streaming')
