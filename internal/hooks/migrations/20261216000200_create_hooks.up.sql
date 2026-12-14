CREATE TABLE "hooks" (
    "id" uuid PRIMARY KEY,
    "app_id" uuid NOT NULL,
    "channel_type" text NOT NULL,
    "url" text NOT NULL,
    "secret_ciphertext" text NOT NULL,
    "secret_nonce" text NOT NULL,
    "secret_last4" text NOT NULL,
    "timeout_ms" integer NOT NULL,
    "failure_mode" text NOT NULL,
    "enabled" boolean NOT NULL,
    "failures" integer NOT NULL,
    "window_start" timestamptz,
    "paused_until" timestamptz,
    "last_error" text NOT NULL,
    "last_failure_at" timestamptz,
    "created_at" timestamptz NOT NULL DEFAULT NOW(),
    "updated_at" timestamptz NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS "hooks_app_type" ON "hooks" ("app_id", "channel_type");
