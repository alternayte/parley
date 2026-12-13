-- D-21: every change that clients see appends one row here in its transaction.
CREATE TABLE dispatch_config (
    id          boolean PRIMARY KEY DEFAULT true CHECK (id),
    partitions  integer NOT NULL CHECK (partitions BETWEEN 1 AND 1024),
    changed_at  timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT ON dispatch_config TO parley_app;

CREATE TABLE event_log (
    id                  bigserial NOT NULL,
    xid                 xid8 NOT NULL DEFAULT pg_current_xact_id(),
    app_id              uuid,
    cid                 text,
    user_id             text,
    seq                 bigint,
    kind                text NOT NULL,
    refs                jsonb NOT NULL DEFAULT '{}'::jsonb,
    audience            text[],
    members_version     bigint,
    dispatch_partition  integer NOT NULL,
    created_at          timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (id, created_at)
) PARTITION BY RANGE (created_at);

CREATE TABLE event_log_default PARTITION OF event_log DEFAULT;

CREATE INDEX event_log_xid ON event_log (xid);
CREATE INDEX event_log_app_cid_xid ON event_log (app_id, cid, xid);
CREATE INDEX event_log_partition_xid ON event_log (dispatch_partition, xid);

ALTER TABLE event_log ENABLE ROW LEVEL SECURITY;
ALTER TABLE event_log FORCE ROW LEVEL SECURITY;
CREATE POLICY event_log_app ON event_log
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
CREATE POLICY event_log_instance_reader ON event_log FOR SELECT
    USING (current_setting('parley.instance_reader', true) = 'on');

GRANT SELECT, INSERT ON event_log TO parley_app;
GRANT USAGE ON SEQUENCE event_log_id_seq TO parley_app;

-- §17: the only partition DDL. parley_app may only execute these.
CREATE FUNCTION ensure_event_partitions() RETURNS integer
LANGUAGE plpgsql SECURITY DEFINER SET search_path = parley, pg_catalog AS $$
DECLARE
    d date;
    made integer := 0;
    name text;
BEGIN
    FOR i IN 0..7 LOOP
        d := (now() AT TIME ZONE 'UTC')::date + i;
        name := 'event_log_' || to_char(d, 'YYYYMMDD');
        IF to_regclass('parley.' || name) IS NULL THEN
            -- Rows already in the default partition for that day keep it there.
            IF NOT EXISTS (SELECT 1 FROM event_log_default
                           WHERE created_at >= d::timestamp AT TIME ZONE 'UTC'
                             AND created_at < (d + 1)::timestamp AT TIME ZONE 'UTC') THEN
                EXECUTE format('CREATE TABLE %I PARTITION OF event_log FOR VALUES FROM (%L) TO (%L)',
                               name, d::timestamp AT TIME ZONE 'UTC', (d + 1)::timestamp AT TIME ZONE 'UTC');
                made := made + 1;
            END IF;
        END IF;
    END LOOP;
    RETURN made;
END $$;

CREATE FUNCTION drop_event_partitions(older_than timestamptz) RETURNS integer
LANGUAGE plpgsql SECURITY DEFINER SET search_path = parley, pg_catalog AS $$
DECLARE
    r record;
    dropped integer := 0;
    upper_bound timestamptz;
BEGIN
    FOR r IN
        SELECT c.relname, pg_get_expr(c.relpartbound, c.oid) AS bound
        FROM pg_inherits i
        JOIN pg_class c ON c.oid = i.inhrelid
        WHERE i.inhparent = 'parley.event_log'::regclass AND c.relname <> 'event_log_default'
    LOOP
        upper_bound := substring(r.bound FROM 'TO \(''([^'']+)''\)')::timestamptz;
        IF upper_bound <= older_than THEN
            EXECUTE format('DROP TABLE %I', r.relname);
            dropped := dropped + 1;
        END IF;
    END LOOP;
    DELETE FROM event_log_default WHERE created_at < older_than;
    RETURN dropped;
END $$;

REVOKE ALL ON FUNCTION ensure_event_partitions() FROM PUBLIC;
REVOKE ALL ON FUNCTION drop_event_partitions(timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION ensure_event_partitions() TO parley_app;
GRANT EXECUTE ON FUNCTION drop_event_partitions(timestamptz) TO parley_app;

-- Reader cursors (D-21, D-24).
CREATE TABLE consumer_checkpoints (
    consumer    text NOT NULL,
    partition   integer NOT NULL,
    cursor      text NOT NULL,
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (consumer, partition)
);
GRANT SELECT, INSERT, UPDATE, DELETE ON consumer_checkpoints TO parley_app;
