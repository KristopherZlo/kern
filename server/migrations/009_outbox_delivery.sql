ALTER TABLE outbox
    ADD COLUMN message_id uuid REFERENCES messages(id) ON DELETE SET NULL,
    ADD COLUMN attempt_count integer NOT NULL DEFAULT 0 CHECK (attempt_count >= 0);

CREATE UNIQUE INDEX outbox_message_idx
    ON outbox (message_id)
    WHERE message_id IS NOT NULL;
