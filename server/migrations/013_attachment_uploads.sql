CREATE TABLE attachment_uploads (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    file_name text NOT NULL,
    content_type text NOT NULL,
    byte_size bigint NOT NULL CHECK (byte_size >= 0),
    content bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL DEFAULT now() + interval '24 hours'
);

CREATE INDEX attachment_uploads_expiry_idx ON attachment_uploads (expires_at);

ALTER TABLE drafts ADD COLUMN attachment_upload_ids uuid[] NOT NULL DEFAULT '{}';
ALTER TABLE outbox ADD COLUMN attachment_upload_ids uuid[] NOT NULL DEFAULT '{}';
ALTER TABLE attachments ADD COLUMN upload_id uuid REFERENCES attachment_uploads(id) ON DELETE SET NULL;
