-- Instance settings (§17, REQ-CORE-007): one row, versioned through settings_history with scope instance.
CREATE TABLE instance_settings (
    id boolean PRIMARY KEY DEFAULT true CHECK (id),
    settings jsonb NOT NULL,
    revision integer NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO instance_settings (settings, revision) VALUES ('{}', 1);
GRANT SELECT, UPDATE ON instance_settings TO parley_app;
