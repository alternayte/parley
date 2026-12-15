-- A sync reads the caller's events without a channel (user.updated, presence, app-wide bans) beside its channels'
-- events. Without this index that branch reads every user event of the app in the cursor's range and then filters
-- by user; a reconnect burst made each sync read tens of thousands of rows.
CREATE INDEX event_log_user_xid ON event_log (app_id, user_id, xid) WHERE cid IS NULL;
