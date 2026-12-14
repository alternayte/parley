-- D-10: row-level security and grants for webhooks, and the deliveries log (§5, kept 14 days).
ALTER TABLE webhooks ENABLE ROW LEVEL SECURITY;
ALTER TABLE webhooks FORCE ROW LEVEL SECURITY;
CREATE POLICY webhooks_app ON webhooks
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON webhooks TO parley_app;

CREATE TABLE deliveries_log (
    app_id uuid NOT NULL,
    id bigserial NOT NULL,
    outbox_id uuid,
    delivery_id uuid NOT NULL,
    kind text NOT NULL,
    target text NOT NULL,
    event_log_id bigint,
    status text NOT NULL,
    http_status integer,
    error text NOT NULL DEFAULT '',
    attempt integer NOT NULL,
    at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (app_id, id)
);
CREATE INDEX deliveries_log_target ON deliveries_log (app_id, target, at DESC);
CREATE INDEX deliveries_log_delivery ON deliveries_log (app_id, delivery_id);
CREATE INDEX deliveries_log_at ON deliveries_log (at);
ALTER TABLE deliveries_log ENABLE ROW LEVEL SECURITY;
ALTER TABLE deliveries_log FORCE ROW LEVEL SECURITY;
CREATE POLICY deliveries_log_app ON deliveries_log
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON deliveries_log TO parley_app;
GRANT USAGE ON SEQUENCE deliveries_log_id_seq TO parley_app;
