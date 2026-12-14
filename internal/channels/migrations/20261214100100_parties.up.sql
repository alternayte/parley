CREATE TABLE party_history (
    app_id uuid NOT NULL,
    cid text NOT NULL,
    user_id text NOT NULL,
    party text NOT NULL,
    alias_no integer NOT NULL,
    "from" timestamptz NOT NULL DEFAULT now(),
    "to" timestamptz,
    id bigserial PRIMARY KEY
);
CREATE INDEX party_history_member ON party_history (app_id, cid, user_id);
ALTER TABLE party_history ENABLE ROW LEVEL SECURITY;
ALTER TABLE party_history FORCE ROW LEVEL SECURITY;
CREATE POLICY party_history_app ON party_history
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON party_history TO parley_app;
GRANT USAGE ON SEQUENCE party_history_id_seq TO parley_app;

CREATE TABLE party_counters (
    app_id uuid NOT NULL,
    cid text NOT NULL,
    party text NOT NULL,
    next_alias_no integer NOT NULL,
    PRIMARY KEY (app_id, cid, party)
);
ALTER TABLE party_counters ENABLE ROW LEVEL SECURITY;
ALTER TABLE party_counters FORCE ROW LEVEL SECURITY;
CREATE POLICY party_counters_app ON party_counters
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON party_counters TO parley_app;
