CREATE TABLE user_contacts (
    app_id uuid NOT NULL,
    user_id text NOT NULL,
    contact_id text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (app_id, user_id, contact_id),
    FOREIGN KEY (app_id, user_id) REFERENCES users (app_id, id) ON DELETE CASCADE,
    FOREIGN KEY (app_id, contact_id) REFERENCES users (app_id, id) ON DELETE CASCADE
);
CREATE INDEX user_contacts_contact ON user_contacts (app_id, contact_id);
ALTER TABLE user_contacts ENABLE ROW LEVEL SECURITY;
ALTER TABLE user_contacts FORCE ROW LEVEL SECURITY;
CREATE POLICY user_contacts_app ON user_contacts
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON user_contacts TO parley_app;
