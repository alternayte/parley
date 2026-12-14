-- Full-text search (D-14, §11.2): the simple configuration over unaccented text.
CREATE OR REPLACE FUNCTION parley.search_text(t text) RETURNS text
    LANGUAGE sql IMMUTABLE PARALLEL SAFE STRICT
    AS $$ SELECT parley.unaccent('parley.unaccent'::regdictionary, t) $$;
ALTER TABLE messages ADD COLUMN search tsvector
    GENERATED ALWAYS AS (to_tsvector('simple'::regconfig, parley.search_text(text))) STORED;
CREATE INDEX messages_search ON messages USING gin (search);
GRANT EXECUTE ON FUNCTION parley.search_text(text) TO parley_app;
