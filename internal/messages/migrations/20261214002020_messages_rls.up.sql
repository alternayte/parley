ALTER TABLE messages ENABLE ROW LEVEL SECURITY;
ALTER TABLE messages FORCE ROW LEVEL SECURITY;
CREATE POLICY messages_app ON messages
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON messages TO parley_app;

ALTER TABLE messages ALTER COLUMN audience DROP NOT NULL, ALTER COLUMN mentions SET DEFAULT '{}',
    ALTER COLUMN thread_participants SET DEFAULT '{}', ALTER COLUMN reply_count SET DEFAULT 0,
    ALTER COLUMN attachments SET DEFAULT '[]', ALTER COLUMN custom SET DEFAULT '{}';
CREATE INDEX messages_seq ON messages (app_id, cid, seq DESC);
CREATE INDEX messages_thread ON messages (app_id, cid, parent_id, seq) WHERE parent_id IS NOT NULL;
CREATE UNIQUE INDEX messages_client_msg_id ON messages (app_id, cid, user_id, client_msg_id) WHERE client_msg_id IS NOT NULL;
