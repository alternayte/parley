ALTER TABLE channel_types ENABLE ROW LEVEL SECURITY;
ALTER TABLE channel_types FORCE ROW LEVEL SECURITY;
CREATE POLICY channel_types_app ON channel_types
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON channel_types TO parley_app;
