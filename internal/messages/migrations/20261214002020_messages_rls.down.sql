DROP INDEX IF EXISTS messages_client_msg_id;
DROP INDEX IF EXISTS messages_thread;
DROP INDEX IF EXISTS messages_seq;
DROP POLICY IF EXISTS messages_app ON messages;
