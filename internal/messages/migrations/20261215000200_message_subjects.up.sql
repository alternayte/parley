-- Record messages name their sender by subject (D-22): client_msg_id is unique per subject there.
CREATE UNIQUE INDEX messages_subject_client_msg_id ON messages (app_id, cid, subject_id, client_msg_id)
    WHERE client_msg_id IS NOT NULL AND subject_id IS NOT NULL;
