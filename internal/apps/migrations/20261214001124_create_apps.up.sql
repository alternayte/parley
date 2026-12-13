CREATE TABLE "app_secrets" (
    "id" uuid PRIMARY KEY,
    "app_id" uuid NOT NULL,
    "ciphertext" text NOT NULL,
    "nonce" text NOT NULL,
    "key_version" integer NOT NULL,
    "last4" text NOT NULL,
    "revoked_at" timestamptz,
    "created_at" timestamptz NOT NULL DEFAULT NOW(),
    "updated_at" timestamptz NOT NULL DEFAULT NOW()
);

CREATE TABLE "apps" (
    "id" uuid PRIMARY KEY,
    "name" text NOT NULL,
    "api_key" text NOT NULL,
    "status" text NOT NULL,
    "settings" jsonb NOT NULL,
    "settings_revision" integer NOT NULL,
    "tokens_revoked_at" timestamptz,
    "deleted_at" timestamptz,
    "created_at" timestamptz NOT NULL DEFAULT NOW(),
    "updated_at" timestamptz NOT NULL DEFAULT NOW()
);

CREATE TABLE "data_keys" (
    "id" uuid PRIMARY KEY,
    "app_id" uuid,
    "wrapped_key" text NOT NULL,
    "nonce" text NOT NULL,
    "key_version" integer NOT NULL,
    "created_at" timestamptz NOT NULL DEFAULT NOW(),
    "updated_at" timestamptz NOT NULL DEFAULT NOW()
);

CREATE TABLE "settings_history" (
    "id" uuid PRIMARY KEY,
    "scope" text NOT NULL,
    "app_id" uuid,
    "key" text NOT NULL,
    "old" jsonb NOT NULL,
    "new" jsonb NOT NULL,
    "revision" integer NOT NULL,
    "changed_by" text NOT NULL,
    "created_at" timestamptz NOT NULL DEFAULT NOW(),
    "updated_at" timestamptz NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS "uq_apps_api_key" ON "apps" ("api_key");
CREATE INDEX IF NOT EXISTS "idx_app_secrets_app_id" ON "app_secrets" ("app_id");
CREATE UNIQUE INDEX IF NOT EXISTS "uq_data_keys_app_id" ON "data_keys" ("app_id");
CREATE INDEX IF NOT EXISTS "idx_settings_history_app_id" ON "settings_history" ("app_id");
