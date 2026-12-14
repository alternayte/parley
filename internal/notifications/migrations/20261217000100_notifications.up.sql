-- §5 notifications and notification_prefs, with row-level security (D-10).
CREATE TABLE notifications (
    app_id uuid NOT NULL,
    id uuid NOT NULL,
    user_id text NOT NULL,
    category text NOT NULL,
    title text NOT NULL,
    body text NOT NULL DEFAULT '',
    url text NOT NULL DEFAULT '',
    data jsonb NOT NULL DEFAULT '{}',
    actor_user_id text,
    cid text,
    group_key text,
    listed boolean NOT NULL DEFAULT true,
    read_at timestamptz,
    seen_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (app_id, id),
    FOREIGN KEY (app_id, user_id) REFERENCES users (app_id, id) ON DELETE CASCADE
);
CREATE INDEX notifications_user ON notifications (app_id, user_id, created_at DESC, id DESC);
CREATE INDEX notifications_group ON notifications (app_id, user_id, group_key) WHERE group_key IS NOT NULL AND read_at IS NULL;
CREATE INDEX notifications_actor ON notifications (app_id, actor_user_id) WHERE actor_user_id IS NOT NULL;
CREATE INDEX notifications_expires ON notifications (expires_at);
ALTER TABLE notifications ENABLE ROW LEVEL SECURITY;
ALTER TABLE notifications FORCE ROW LEVEL SECURITY;
CREATE POLICY notifications_app ON notifications
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON notifications TO parley_app;

CREATE TABLE notification_prefs (
    app_id uuid NOT NULL,
    user_id text NOT NULL,
    category text NOT NULL,
    in_app boolean NOT NULL,
    push boolean NOT NULL,
    email boolean NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (app_id, user_id, category),
    FOREIGN KEY (app_id, user_id) REFERENCES users (app_id, id) ON DELETE CASCADE
);
ALTER TABLE notification_prefs ENABLE ROW LEVEL SECURITY;
ALTER TABLE notification_prefs FORCE ROW LEVEL SECURITY;
CREATE POLICY notification_prefs_app ON notification_prefs
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON notification_prefs TO parley_app;
