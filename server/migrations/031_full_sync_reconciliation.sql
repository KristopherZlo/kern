ALTER TABLE provider_sync_states
    ADD COLUMN full_sync_generation uuid;

ALTER TABLE messages
    ADD COLUMN full_sync_generation uuid;

CREATE INDEX messages_full_sync_generation_idx
    ON messages (mail_account_id, full_sync_generation)
    WHERE provider_message_id IS NOT NULL AND deleted_at IS NULL;
