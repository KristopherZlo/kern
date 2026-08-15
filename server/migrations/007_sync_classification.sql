ALTER TABLE messages
    ADD COLUMN automated boolean NOT NULL DEFAULT false;

ALTER TABLE folder_conversations
    ADD COLUMN source text NOT NULL DEFAULT 'manual'
        CHECK (source IN ('manual', 'automatic'));
