-- Parley database roles. A database admin runs this file once, before QueueBox and `parley migrate`.
--
--   psql "$ADMIN_DATABASE_URL" \
--     -v owner_password="$PARLEY_OWNER_PASSWORD" \
--     -v app_password="$PARLEY_APP_PASSWORD" \
--     -v queuebox_password="$QUEUEBOX_DB_PASSWORD" \
--     -f deploy/sql/roles.sql
--
-- The file is safe to run again. It never grants BYPASSRLS or SUPERUSER.

\set ON_ERROR_STOP on

SELECT format('CREATE ROLE parley_owner LOGIN PASSWORD %L NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE', :'owner_password')
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'parley_owner') \gexec
SELECT format('CREATE ROLE parley_app LOGIN PASSWORD %L NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE', :'app_password')
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'parley_app') \gexec
SELECT format('CREATE ROLE queuebox LOGIN PASSWORD %L NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE', :'queuebox_password')
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'queuebox') \gexec

ALTER ROLE parley_owner NOSUPERUSER NOBYPASSRLS;
ALTER ROLE parley_app NOSUPERUSER NOBYPASSRLS;
ALTER ROLE queuebox NOSUPERUSER NOBYPASSRLS;

-- Runtime limits for parley_app (§8.2).
ALTER ROLE parley_app SET idle_in_transaction_session_timeout = '30s';
ALTER ROLE parley_app SET statement_timeout = '30s';
ALTER ROLE parley_app SET search_path = parley;
ALTER ROLE parley_owner SET search_path = parley;

SELECT format('GRANT CONNECT ON DATABASE %I TO parley_owner, parley_app, queuebox', current_database()) \gexec

CREATE SCHEMA IF NOT EXISTS parley AUTHORIZATION parley_owner;
CREATE SCHEMA IF NOT EXISTS queuebox AUTHORIZATION queuebox;
REVOKE ALL ON SCHEMA parley FROM PUBLIC;
REVOKE ALL ON SCHEMA queuebox FROM PUBLIC;
GRANT USAGE ON SCHEMA parley TO parley_app;
REVOKE CREATE ON SCHEMA public FROM PUBLIC;

-- Extensions that Parley needs. They need a database admin to create them.
CREATE EXTENSION IF NOT EXISTS unaccent WITH SCHEMA parley;

-- Appendix H: parley_app reads and writes QueueBox rows, QueueBox owns them.
GRANT USAGE ON SCHEMA queuebox TO parley_app, parley_owner;
ALTER DEFAULT PRIVILEGES FOR ROLE queuebox IN SCHEMA queuebox GRANT USAGE ON SEQUENCES TO parley_app;

-- QueueBox creates its tables after this file runs. This function, owned by queuebox, gives parley_app the
-- table grants of Appendix H. `parley migrate` calls it after it checks that QueueBox has migrated.
CREATE OR REPLACE FUNCTION queuebox.grant_parley_app() RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = queuebox, pg_catalog AS $$
BEGIN
  GRANT SELECT, INSERT ON queuebox.outbox TO parley_app;
  GRANT SELECT, UPDATE ON queuebox.inbox TO parley_app;
  GRANT SELECT ON queuebox.flyway_schema_history TO parley_app;
  GRANT USAGE ON ALL SEQUENCES IN SCHEMA queuebox TO parley_app;
END $$;
ALTER FUNCTION queuebox.grant_parley_app() OWNER TO queuebox;
REVOKE ALL ON FUNCTION queuebox.grant_parley_app() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION queuebox.grant_parley_app() TO parley_owner;
