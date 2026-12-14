CREATE TABLE "access_tokens" (
    "id" uuid PRIMARY KEY,
    "app_id" uuid,
    "name" text NOT NULL,
    "kind" text NOT NULL,
    "scopes" text[] NOT NULL,
    "hash" text NOT NULL,
    "prefix" text NOT NULL,
    "created_by" text NOT NULL,
    "expires_at" timestamptz NOT NULL,
    "revoked_at" timestamptz,
    "last_used_at" timestamptz,
    "created_at" timestamptz NOT NULL DEFAULT NOW(),
    "updated_at" timestamptz NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS "idx_access_tokens_app_id" ON "access_tokens" ("app_id");
CREATE UNIQUE INDEX IF NOT EXISTS "uq_access_tokens_hash" ON "access_tokens" ("hash");
