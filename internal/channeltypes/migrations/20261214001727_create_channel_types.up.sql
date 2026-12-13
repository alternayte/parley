CREATE TABLE "channel_types" (
    "app_id" uuid NOT NULL,
    "name" text NOT NULL,
    "config" jsonb NOT NULL,
    "policy_template_id" uuid,
    "record" boolean NOT NULL,
    "revision" integer NOT NULL,
    "created_at" timestamptz NOT NULL DEFAULT NOW(),
    "updated_at" timestamptz NOT NULL DEFAULT NOW(),
    PRIMARY KEY ("app_id", "name")
);
