-- The Enterprise licence key of the instance (one row).
CREATE TABLE licence (
    id boolean PRIMARY KEY DEFAULT true CHECK (id),
    key text NOT NULL,
    claims jsonb NOT NULL,
    verified_at timestamptz NOT NULL
);
GRANT SELECT, INSERT, UPDATE ON licence TO parley_app;
