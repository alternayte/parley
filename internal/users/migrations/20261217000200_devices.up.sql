-- §5 devices: push tokens and Web Push subscriptions of users, encrypted under the app data key (D-13).
CREATE TABLE devices (
    app_id uuid NOT NULL,
    id uuid NOT NULL,
    user_id text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('apns', 'fcm', 'webpush')),
    token_hash text NOT NULL,
    ciphertext bytea NOT NULL,
    nonce bytea NOT NULL,
    key_version integer NOT NULL,
    last4 text NOT NULL,
    provider_name text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (app_id, id),
    UNIQUE (app_id, kind, token_hash),
    FOREIGN KEY (app_id, user_id) REFERENCES users (app_id, id) ON DELETE CASCADE
);
CREATE INDEX devices_user ON devices (app_id, user_id);
ALTER TABLE devices ENABLE ROW LEVEL SECURITY;
ALTER TABLE devices FORCE ROW LEVEL SECURITY;
CREATE POLICY devices_app ON devices
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON devices TO parley_app;
