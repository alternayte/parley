ALTER TABLE reactions ENABLE ROW LEVEL SECURITY;
ALTER TABLE reactions FORCE ROW LEVEL SECURITY;
CREATE POLICY reactions_app ON reactions
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON reactions TO parley_app;

ALTER TABLE reactions ALTER COLUMN score SET DEFAULT 1;
CREATE UNIQUE INDEX reactions_user_type ON reactions (app_id, message_id, user_id, type) WHERE user_id IS NOT NULL;
CREATE UNIQUE INDEX reactions_subject_type ON reactions (app_id, message_id, subject_id, type) WHERE subject_id IS NOT NULL;
CREATE INDEX reactions_message ON reactions (app_id, message_id);
