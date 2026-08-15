ALTER TABLE conversations
    ADD COLUMN participant_key text NOT NULL DEFAULT '';

CREATE UNIQUE INDEX conversations_user_participant_key_idx
    ON conversations (user_id, participant_key)
    WHERE participant_key <> '';

ALTER TABLE messages
    ADD COLUMN provider_labels text[] NOT NULL DEFAULT '{}';
