-- §14: word and regex blocklists per app.
CREATE TABLE blocklists (
    app_id uuid NOT NULL,
    name text NOT NULL,
    mode text NOT NULL CHECK (mode IN ('word', 'regex')),
    words text[] NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (app_id, name)
);
ALTER TABLE blocklists ENABLE ROW LEVEL SECURITY;
ALTER TABLE blocklists FORCE ROW LEVEL SECURITY;
CREATE POLICY blocklists_app ON blocklists
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON blocklists TO parley_app;
