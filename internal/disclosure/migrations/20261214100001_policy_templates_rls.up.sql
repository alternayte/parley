CREATE UNIQUE INDEX policy_templates_name ON policy_templates (app_id, name);
CREATE UNIQUE INDEX policy_template_versions_id ON policy_template_versions (app_id, version_id);
ALTER TABLE policy_templates ENABLE ROW LEVEL SECURITY;
ALTER TABLE policy_templates FORCE ROW LEVEL SECURITY;
CREATE POLICY policy_templates_app ON policy_templates
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON policy_templates TO parley_app;
ALTER TABLE policy_template_versions ENABLE ROW LEVEL SECURITY;
ALTER TABLE policy_template_versions FORCE ROW LEVEL SECURITY;
CREATE POLICY policy_template_versions_app ON policy_template_versions
    USING (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid)
    WITH CHECK (app_id IS NOT DISTINCT FROM nullif(current_setting('parley.app_id', true), '')::uuid);
-- Versions are immutable (REQ-DSC-003): the runtime role inserts and reads them only.
GRANT SELECT, INSERT, DELETE ON policy_template_versions TO parley_app;
