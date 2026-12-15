-- A send unhides the members who hid the channel. Few members are hidden, so this partial index makes that update
-- touch no rows of a channel without hidden members, instead of each member row.
CREATE INDEX channel_members_hidden ON channel_members (app_id, cid) WHERE hidden AND left_at IS NULL;
