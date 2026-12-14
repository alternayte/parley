-- Transcript exports (§10.5) and user exports (§16): a job per request; the result is an object that a signed link serves for 1 hour.
CREATE TABLE exports (
    app_id uuid NOT NULL,
    id uuid NOT NULL,
    kind text NOT NULL DEFAULT 'channel',
    cid text NOT NULL DEFAULT '',
    view text NOT NULL,
    viewer text NOT NULL DEFAULT '',
    include_record boolean NOT NULL DEFAULT false,
    status text NOT NULL,
    object_key text NOT NULL DEFAULT '',
    error text NOT NULL DEFAULT '',
    requested_by text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    done_at timestamptz,
    PRIMARY KEY (app_id, id)
);
CREATE INDEX exports_open ON exports (app_id, created_at) WHERE status IN ('pending', 'running');
ALTER TABLE exports ENABLE ROW LEVEL SECURITY;
ALTER TABLE exports FORCE ROW LEVEL SECURITY;
CREATE POLICY exports_app ON exports
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON exports TO parley_app;
