-- drel's inbox for ingest (D-07, §12.4): one row per processed command ID. The command ID starts with the app ID.
CREATE TABLE ingest_inbox (
    message_id text NOT NULL,
    handler text NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now(),
    processed_at timestamptz,
    attempts integer NOT NULL DEFAULT 0,
    last_error text,
    PRIMARY KEY (message_id, handler)
);
CREATE INDEX ingest_inbox_received ON ingest_inbox (received_at);
GRANT SELECT, INSERT, UPDATE, DELETE ON ingest_inbox TO parley_app;
