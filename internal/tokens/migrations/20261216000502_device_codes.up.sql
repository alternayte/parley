-- Device authorization (RFC 8628) for parley login: the CLI polls with the device code, a dashboard account approves
-- the user code. The access token is made at the poll after approval; no secret is stored here.
CREATE TABLE device_codes (
    device_hash text PRIMARY KEY,
    user_code text NOT NULL UNIQUE,
    client_name text NOT NULL,
    status text NOT NULL DEFAULT 'pending',
    app_id uuid,
    scopes text[] NOT NULL DEFAULT '{}',
    approved_by text,
    last_poll_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);
CREATE INDEX device_codes_expires ON device_codes (expires_at);
GRANT SELECT, INSERT, UPDATE, DELETE ON device_codes TO parley_app;
