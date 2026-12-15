-- Usage per app per UTC day (§5 usage_daily, REQ-OPS-004). The usage jobs write it; nothing else changes it.
CREATE TABLE usage_daily (
    app_id uuid NOT NULL,
    day date NOT NULL,
    mau_new integer NOT NULL DEFAULT 0,
    peak_connections integer NOT NULL DEFAULT 0,
    messages bigint NOT NULL DEFAULT 0,
    storage_bytes bigint NOT NULL DEFAULT 0,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (app_id, day)
);
ALTER TABLE usage_daily ENABLE ROW LEVEL SECURITY;
ALTER TABLE usage_daily FORCE ROW LEVEL SECURITY;
CREATE POLICY usage_daily_app ON usage_daily
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON usage_daily TO parley_app;
