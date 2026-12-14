-- Email digest state per user (§13.3): pending_since is the oldest message that reached the user while no socket
-- of theirs was open; a socket clears it.
CREATE TABLE digest_state (
    app_id uuid NOT NULL,
    user_id text NOT NULL,
    last_sent_at timestamptz,
    pending_since timestamptz,
    PRIMARY KEY (app_id, user_id),
    FOREIGN KEY (app_id, user_id) REFERENCES users (app_id, id) ON DELETE CASCADE
);
CREATE INDEX digest_state_pending ON digest_state (app_id, pending_since) WHERE pending_since IS NOT NULL;
ALTER TABLE digest_state ENABLE ROW LEVEL SECURITY;
ALTER TABLE digest_state FORCE ROW LEVEL SECURITY;
CREATE POLICY digest_state_app ON digest_state
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON digest_state TO parley_app;
