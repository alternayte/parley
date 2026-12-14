-- SMTP settings (§13.3): one instance row (app_id NULL) and an optional override per app. smtp is sealed with the
-- data key of the app, or the instance key for the instance row.
CREATE TABLE email_settings (
    scope text NOT NULL CHECK (scope IN ('instance', 'app')),
    app_id uuid,
    smtp bytea NOT NULL,
    nonce bytea NOT NULL,
    key_version int NOT NULL,
    from_address text NOT NULL,
    digest_delay_min int NOT NULL DEFAULT 30 CHECK (digest_delay_min BETWEEN 1 AND 1440),
    tested_at timestamptz,
    test_result text NOT NULL DEFAULT '',
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((scope = 'instance') = (app_id IS NULL))
);
CREATE UNIQUE INDEX email_settings_scope ON email_settings (coalesce(app_id, '00000000-0000-0000-0000-000000000000'::uuid));
ALTER TABLE email_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE email_settings FORCE ROW LEVEL SECURITY;
CREATE POLICY email_settings_app ON email_settings
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON email_settings TO parley_app;
