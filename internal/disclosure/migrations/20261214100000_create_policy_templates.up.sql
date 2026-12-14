CREATE TABLE "policy_templates" (
    "app_id" uuid NOT NULL,
    "id" uuid NOT NULL,
    "name" text NOT NULL,
    "latest_version" integer NOT NULL,
    "created_at" timestamptz NOT NULL DEFAULT NOW(),
    "updated_at" timestamptz NOT NULL DEFAULT NOW(),
    PRIMARY KEY ("app_id", "id")
);

CREATE TABLE "policy_template_versions" (
    "app_id" uuid NOT NULL,
    "template_id" uuid NOT NULL,
    "version" integer NOT NULL,
    "version_id" uuid NOT NULL,
    "definition" jsonb NOT NULL,
    "created_by" text NOT NULL,
    "created_at" timestamptz NOT NULL DEFAULT NOW(),
    "updated_at" timestamptz NOT NULL DEFAULT NOW(),
    PRIMARY KEY ("app_id", "template_id", "version")
);
