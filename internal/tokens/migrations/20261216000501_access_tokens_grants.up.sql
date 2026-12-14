-- access_tokens is an instance table (no RLS): the lookup by hash runs before the app is known. It holds only hashes.
-- Tokens are revoked, never deleted, so the audit trail keeps the token name.
GRANT SELECT, INSERT, UPDATE ON access_tokens TO parley_app;
