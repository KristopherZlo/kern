ALTER TABLE mail_accounts
    ALTER COLUMN encrypted_credentials DROP NOT NULL;

ALTER TABLE conversations
    ADD COLUMN primary_mail_account_id uuid REFERENCES mail_accounts(id) ON DELETE CASCADE,
    ADD COLUMN display_address text NOT NULL DEFAULT '',
    ADD COLUMN initials text NOT NULL DEFAULT '',
    ADD COLUMN color text NOT NULL DEFAULT '#5f6f78',
    ADD COLUMN preview text NOT NULL DEFAULT '',
    ADD COLUMN pinned boolean NOT NULL DEFAULT false;

ALTER TABLE messages
    ALTER COLUMN provider_message_id DROP NOT NULL,
    ADD COLUMN sender_kind text NOT NULL DEFAULT 'them' CHECK (sender_kind IN ('them', 'you')),
    ADD COLUMN author_name text NOT NULL DEFAULT '';

ALTER TABLE messages
    DROP CONSTRAINT messages_mail_account_id_provider_message_id_key;

CREATE UNIQUE INDEX messages_provider_id_idx
    ON messages (mail_account_id, provider_message_id)
    WHERE provider_message_id IS NOT NULL;

ALTER TABLE folders
    ADD COLUMN slug text;

CREATE UNIQUE INDEX folders_user_slug_idx
    ON folders (user_id, slug)
    WHERE slug IS NOT NULL;

CREATE UNIQUE INDEX drafts_user_conversation_idx
    ON drafts (user_id, conversation_id)
    WHERE conversation_id IS NOT NULL;

CREATE TABLE outbox (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    mail_account_id uuid NOT NULL REFERENCES mail_accounts(id) ON DELETE CASCADE,
    conversation_id uuid REFERENCES conversations(id) ON DELETE SET NULL,
    thread_id uuid REFERENCES threads(id) ON DELETE SET NULL,
    reply_to_message_id uuid REFERENCES messages(id) ON DELETE SET NULL,
    recipients jsonb NOT NULL,
    subject text NOT NULL,
    text_body text NOT NULL,
    send_at timestamptz NOT NULL,
    state text NOT NULL DEFAULT 'waiting' CHECK (state IN ('waiting', 'sending', 'sent', 'failed', 'canceled')),
    idempotency_key text NOT NULL,
    provider_message_id text,
    last_error_code text,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (user_id, idempotency_key)
);

CREATE INDEX outbox_ready_idx ON outbox (send_at)
    WHERE state = 'waiting';
