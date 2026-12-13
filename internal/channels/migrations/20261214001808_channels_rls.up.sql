ALTER TABLE channels ENABLE ROW LEVEL SECURITY;
ALTER TABLE channels FORCE ROW LEVEL SECURITY;
CREATE POLICY channels_app ON channels
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON channels TO parley_app;
CREATE UNIQUE INDEX channels_distinct ON channels (app_id, distinct_hash) WHERE distinct_hash IS NOT NULL;
CREATE INDEX channels_type ON channels (app_id, type);

ALTER TABLE channel_members ENABLE ROW LEVEL SECURITY;
ALTER TABLE channel_members FORCE ROW LEVEL SECURITY;
CREATE POLICY channel_members_app ON channel_members
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON channel_members TO parley_app;
CREATE INDEX channel_members_user ON channel_members (app_id, user_id, cid) WHERE left_at IS NULL;
CREATE INDEX channel_members_visible ON channel_members (app_id, user_id, last_visible_at DESC) WHERE left_at IS NULL;

ALTER TABLE channel_members
    ALTER COLUMN party SET DEFAULT '', ALTER COLUMN alias_no SET DEFAULT 0, ALTER COLUMN joined_at SET DEFAULT now(),
    ALTER COLUMN last_read_seq SET DEFAULT 0, ALTER COLUMN unread_count SET DEFAULT 0,
    ALTER COLUMN unread_mentions SET DEFAULT 0, ALTER COLUMN last_visible_seq SET DEFAULT 0,
    ALTER COLUMN notify_level SET DEFAULT 'all', ALTER COLUMN hidden SET DEFAULT false;
