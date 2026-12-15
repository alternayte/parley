-- §14: flags of messages and reports of users, in one table (target_kind message or user). The review queue
-- reads the open rows. reporter_id is null for a flag that a blocklist files.
CREATE TABLE flags (
    app_id uuid NOT NULL,
    id uuid PRIMARY KEY,
    target_kind text NOT NULL CHECK (target_kind IN ('message', 'user')),
    message_id uuid,
    target_user text,
    cid text,
    reporter_id text,
    reason text NOT NULL DEFAULT '',
    status text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'dismissed', 'actioned')),
    decision text NOT NULL DEFAULT '',
    decided_by text NOT NULL DEFAULT '',
    decided_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX flags_queue ON flags (app_id, status, created_at DESC);
CREATE INDEX flags_message ON flags (app_id, message_id) WHERE message_id IS NOT NULL;
ALTER TABLE flags ENABLE ROW LEVEL SECURITY;
ALTER TABLE flags FORCE ROW LEVEL SECURITY;
CREATE POLICY flags_app ON flags
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON flags TO parley_app;
