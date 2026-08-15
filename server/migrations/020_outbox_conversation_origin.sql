ALTER TABLE outbox
    ADD COLUMN created_conversation boolean NOT NULL DEFAULT false;
