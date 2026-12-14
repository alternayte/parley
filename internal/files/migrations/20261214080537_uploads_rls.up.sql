CREATE INDEX IF NOT EXISTS uploads_app_cid ON uploads (app_id, cid);
DROP POLICY IF EXISTS uploads_app ON uploads;
ALTER TABLE uploads ENABLE ROW LEVEL SECURITY;
ALTER TABLE uploads FORCE ROW LEVEL SECURITY;
CREATE POLICY uploads_app ON uploads
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON uploads TO parley_app;
