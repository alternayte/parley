CREATE TABLE "job_runs" (
    "name" text PRIMARY KEY,
    "last_run_at" timestamptz NOT NULL,
    "runs" bigint NOT NULL,
    "created_at" timestamptz NOT NULL DEFAULT NOW(),
    "updated_at" timestamptz NOT NULL DEFAULT NOW()
);
