GRANT SELECT, INSERT, UPDATE, DELETE ON url_previews TO parley_app;
CREATE INDEX IF NOT EXISTS url_previews_updated ON url_previews (updated_at);
