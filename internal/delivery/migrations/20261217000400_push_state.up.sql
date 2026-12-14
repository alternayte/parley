-- The push throttle of §13.2: the last alert per user and channel. The dispatcher writes it in its batch.
CREATE TABLE push_state (
    app_id uuid NOT NULL,
    user_id text NOT NULL,
    cid text NOT NULL,
    last_alert_at timestamptz NOT NULL,
    PRIMARY KEY (app_id, user_id, cid)
);
CREATE INDEX push_state_at ON push_state (last_alert_at);
ALTER TABLE push_state ENABLE ROW LEVEL SECURITY;
ALTER TABLE push_state FORCE ROW LEVEL SECURITY;
CREATE POLICY push_state_app ON push_state
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON push_state TO parley_app;
