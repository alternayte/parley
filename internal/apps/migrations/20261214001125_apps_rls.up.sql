-- D-10: row-level security and grants for the apps feature.
GRANT SELECT, INSERT, UPDATE, DELETE ON apps TO parley_app;

ALTER TABLE app_secrets ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_secrets FORCE ROW LEVEL SECURITY;
CREATE POLICY app_secrets_app ON app_secrets
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON app_secrets TO parley_app;

ALTER TABLE data_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE data_keys FORCE ROW LEVEL SECURITY;
CREATE POLICY data_keys_app ON data_keys
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON data_keys TO parley_app;
CREATE UNIQUE INDEX data_keys_instance ON data_keys ((true)) WHERE app_id IS NULL;

ALTER TABLE settings_history ENABLE ROW LEVEL SECURITY;
ALTER TABLE settings_history FORCE ROW LEVEL SECURITY;
CREATE POLICY settings_history_app ON settings_history
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON settings_history TO parley_app;
