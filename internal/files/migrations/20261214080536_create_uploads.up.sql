CREATE TABLE "uploads" (
    "id" uuid PRIMARY KEY,
    "app_id" uuid NOT NULL,
    "cid" text NOT NULL,
    "user_id" text,
    "subject_id" text,
    "object_key" text NOT NULL,
    "mime" text NOT NULL,
    "size" bigint NOT NULL,
    "sha256" text NOT NULL,
    "original_name" text NOT NULL,
    "display_name" text NOT NULL,
    "scrub" text NOT NULL,
    "scrub_report" text NOT NULL,
    "encrypted" boolean NOT NULL,
    "created_at" timestamptz NOT NULL DEFAULT NOW(),
    "updated_at" timestamptz NOT NULL DEFAULT NOW()
);
