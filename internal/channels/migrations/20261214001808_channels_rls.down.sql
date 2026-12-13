DROP INDEX IF EXISTS channel_members_visible;
DROP INDEX IF EXISTS channel_members_user;
DROP POLICY IF EXISTS channel_members_app ON channel_members;
DROP INDEX IF EXISTS channels_type;
DROP INDEX IF EXISTS channels_distinct;
DROP POLICY IF EXISTS channels_app ON channels;
