DROP TABLE IF EXISTS consumer_checkpoints;
DROP FUNCTION IF EXISTS drop_event_partitions(timestamptz);
DROP FUNCTION IF EXISTS ensure_event_partitions();
DROP TABLE IF EXISTS event_log;
DROP TABLE IF EXISTS dispatch_config;
