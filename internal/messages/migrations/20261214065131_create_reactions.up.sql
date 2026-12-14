CREATE TABLE "reactions" (
    "id" uuid PRIMARY KEY,
    "app_id" uuid NOT NULL,
    "message_id" uuid NOT NULL REFERENCES "messages"("id") ON DELETE CASCADE,
    "cid" text NOT NULL,
    "user_id" text,
    "subject_id" text,
    "type" text NOT NULL,
    "score" integer NOT NULL,
    "created_at" timestamptz NOT NULL DEFAULT NOW(),
    "updated_at" timestamptz NOT NULL DEFAULT NOW()
);