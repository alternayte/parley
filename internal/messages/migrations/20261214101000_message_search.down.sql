DROP INDEX IF EXISTS messages_search;
ALTER TABLE messages DROP COLUMN IF EXISTS search;
DROP FUNCTION IF EXISTS parley.search_text(text);
