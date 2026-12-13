-- §5 dashboard_roles: app_id NULL = instance role. RLS as every app table (D-10).
CREATE TABLE dashboard_roles (
    app_id      uuid,
    account_id  uuid NOT NULL,
    role        text NOT NULL CHECK (role IN ('instance_admin', 'app_admin', 'app_auditor', 'app_moderator', 'app_viewer')),
    created_at  timestamptz NOT NULL DEFAULT now(),
    created_by  text NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX dashboard_roles_unique ON dashboard_roles (coalesce(app_id, '00000000-0000-0000-0000-000000000000'::uuid), account_id);
ALTER TABLE dashboard_roles ENABLE ROW LEVEL SECURITY;
ALTER TABLE dashboard_roles FORCE ROW LEVEL SECURITY;
CREATE POLICY dashboard_roles_app ON dashboard_roles
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON dashboard_roles TO parley_app;

-- One-time setup links for the first instance admin (§6.4). Only a hash of the token is stored.
CREATE TABLE dashboard_setup_tokens (
    token_hash  text PRIMARY KEY,
    email       text NOT NULL,
    expires_at  timestamptz NOT NULL,
    used_at     timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT, INSERT, UPDATE, DELETE ON dashboard_setup_tokens TO parley_app;
