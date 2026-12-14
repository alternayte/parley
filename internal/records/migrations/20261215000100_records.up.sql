-- Record channels (§10, D-22). record_log is append-only for the runtime (SI-10).
CREATE TABLE record_subjects (
    app_id uuid NOT NULL,
    cid text NOT NULL,
    user_id text NOT NULL,
    subject_id text NOT NULL,
    wrapped_key bytea,
    key_nonce bytea,
    key_version integer NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (app_id, cid, user_id)
);
CREATE UNIQUE INDEX record_subjects_subject ON record_subjects (app_id, cid, subject_id);
CREATE INDEX record_subjects_user ON record_subjects (app_id, user_id);

CREATE TABLE record_log (
    app_id uuid NOT NULL,
    cid text NOT NULL,
    rseq bigint NOT NULL,
    kind text NOT NULL,
    subject_id text NOT NULL,
    target_subject_id text,
    message_id uuid,
    revision integer,
    ciphertext bytea,
    nonce bytea,
    audience text[],
    data jsonb NOT NULL,
    created_at timestamptz NOT NULL,
    prev_hash bytea NOT NULL,
    hash bytea NOT NULL,
    PRIMARY KEY (app_id, cid, rseq)
);
CREATE INDEX record_log_message ON record_log (app_id, message_id, revision) WHERE message_id IS NOT NULL;

CREATE TABLE record_anchors (
    app_id uuid NOT NULL,
    cid text NOT NULL,
    rseq bigint NOT NULL,
    hash bytea NOT NULL,
    signed_at timestamptz NOT NULL,
    signature bytea NOT NULL,
    PRIMARY KEY (app_id, cid, rseq)
);

CREATE TABLE record_search (
    app_id uuid NOT NULL,
    cid text NOT NULL,
    message_id uuid NOT NULL,
    subject_id text NOT NULL,
    tsv tsvector NOT NULL,
    PRIMARY KEY (app_id, message_id)
);
CREATE INDEX record_search_tsv ON record_search USING gin (tsv);
CREATE INDEX record_search_subject ON record_search (app_id, cid, subject_id);

DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['record_subjects', 'record_log', 'record_anchors', 'record_search'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format($p$CREATE POLICY %I ON %I
            USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
            WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)$p$, t || '_app', t);
    END LOOP;
END $$;

GRANT SELECT, INSERT ON record_log TO parley_app;
GRANT SELECT, INSERT ON record_anchors TO parley_app;
GRANT SELECT, INSERT, DELETE ON record_subjects TO parley_app;
GRANT SELECT, INSERT, DELETE ON record_search TO parley_app;
