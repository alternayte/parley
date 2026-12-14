CREATE TABLE "webhooks" (
    "id" uuid PRIMARY KEY,
    "app_id" uuid NOT NULL,
    "url" text NOT NULL,
    "events" text[] NOT NULL,
    "disclosure" text NOT NULL,
    "secret_ciphertext" text NOT NULL,
    "secret_nonce" text NOT NULL,
    "secret_last4" text NOT NULL,
    "status" text NOT NULL,
    "consecutive_failures" integer NOT NULL,
    "paused_at" timestamptz,
    "created_at" timestamptz NOT NULL DEFAULT NOW(),
    "updated_at" timestamptz NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS "idx_webhooks_app_id" ON "webhooks" ("app_id");
