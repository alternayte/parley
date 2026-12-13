CREATE TABLE "users" (
    "app_id" uuid NOT NULL,
    "id" text NOT NULL,
    "name" text NOT NULL,
    "image" text NOT NULL,
    "role" text NOT NULL,
    "custom" jsonb NOT NULL,
    "email" text NOT NULL,
    "locale" text NOT NULL,
    "invisible" boolean NOT NULL,
    "deactivated_at" timestamptz,
    "deleted_at" timestamptz,
    "tokens_revoked_before" timestamptz,
    "last_active_at" timestamptz,
    "legal_hold" boolean NOT NULL,
    "created_at" timestamptz NOT NULL DEFAULT NOW(),
    "updated_at" timestamptz NOT NULL DEFAULT NOW(),
    PRIMARY KEY ("app_id", "id")
);
