-- One row per user per month in which the user was active (§5 user_activity), for monthly active users.
CREATE TABLE user_activity (
    app_id uuid NOT NULL,
    user_id text NOT NULL,
    month date NOT NULL,
    first_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (app_id, month, user_id)
);
CREATE INDEX user_activity_user ON user_activity (app_id, user_id);
ALTER TABLE user_activity ENABLE ROW LEVEL SECURITY;
ALTER TABLE user_activity FORCE ROW LEVEL SECURITY;
CREATE POLICY user_activity_app ON user_activity
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON user_activity TO parley_app;
