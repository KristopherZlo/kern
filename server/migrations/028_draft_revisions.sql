ALTER TABLE drafts
    ADD COLUMN revision uuid NOT NULL DEFAULT gen_random_uuid();

ALTER TABLE outbox
    ADD COLUMN draft_id uuid REFERENCES drafts(id) ON DELETE SET NULL,
    ADD COLUMN draft_revision uuid,
    ADD COLUMN request_fingerprint bytea NOT NULL DEFAULT '\x';
