-- §14: bans of a user in one channel (cid) or app-wide (cid null), with an optional end.
CREATE TABLE bans (
    app_id uuid NOT NULL,
    id uuid PRIMARY KEY,
    user_id text NOT NULL,
    cid text,
    reason text NOT NULL DEFAULT '',
    expires_at timestamptz,
    created_by text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX bans_target ON bans (app_id, user_id, coalesce(cid, ''));
ALTER TABLE bans ENABLE ROW LEVEL SECURITY;
ALTER TABLE bans FORCE ROW LEVEL SECURITY;
CREATE POLICY bans_app ON bans
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON bans TO parley_app;
