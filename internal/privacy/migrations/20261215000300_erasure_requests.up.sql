-- Erasure requests (§16): the user ID is stored only as a keyed hash.
CREATE TABLE erasure_requests (
    app_id uuid NOT NULL,
    id uuid NOT NULL,
    user_id_hash text NOT NULL,
    mode text NOT NULL,
    status text NOT NULL,
    whole boolean NOT NULL DEFAULT false,
    channels_waiting text[] NOT NULL DEFAULT '{}',
    requested_by text NOT NULL,
    at timestamptz NOT NULL DEFAULT now(),
    done_at timestamptz,
    PRIMARY KEY (app_id, id)
);
CREATE INDEX erasure_requests_open ON erasure_requests (app_id, status) WHERE status <> 'done';
ALTER TABLE erasure_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE erasure_requests FORCE ROW LEVEL SECURITY;
CREATE POLICY erasure_requests_app ON erasure_requests
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON erasure_requests TO parley_app;
