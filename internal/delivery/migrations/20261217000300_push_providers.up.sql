-- §5 push_providers: APNs, FCM and Web Push settings per app. The credentials are encrypted under the app data key
-- (D-13); info holds only fields that are not secret.
CREATE TABLE push_providers (
    app_id uuid NOT NULL,
    id uuid NOT NULL,
    kind text NOT NULL CHECK (kind IN ('apns', 'fcm', 'webpush')),
    name text NOT NULL,
    info jsonb NOT NULL DEFAULT '{}',
    ciphertext bytea NOT NULL,
    nonce bytea NOT NULL,
    key_version integer NOT NULL,
    tested_at timestamptz,
    test_result text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (app_id, id),
    UNIQUE (app_id, kind, name)
);
ALTER TABLE push_providers ENABLE ROW LEVEL SECURITY;
ALTER TABLE push_providers FORCE ROW LEVEL SECURITY;
CREATE POLICY push_providers_app ON push_providers
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON push_providers TO parley_app;
