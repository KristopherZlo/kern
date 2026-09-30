ALTER TABLE messages
    DROP CONSTRAINT messages_delivery_state_check;

ALTER TABLE messages
    ADD CONSTRAINT messages_delivery_state_check
    CHECK (delivery_state IN ('waiting', 'sent', 'failed', 'unknown'));
