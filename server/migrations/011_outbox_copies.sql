ALTER TABLE outbox
    ADD COLUMN cc_recipients jsonb NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN bcc_recipients jsonb NOT NULL DEFAULT '[]'::jsonb;
