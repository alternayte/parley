CREATE TABLE "url_previews" (
    "url_hash" text PRIMARY KEY,
    "data" jsonb NOT NULL,
    "status" text NOT NULL,
    "created_at" timestamptz NOT NULL DEFAULT NOW(),
    "updated_at" timestamptz NOT NULL DEFAULT NOW()
);
