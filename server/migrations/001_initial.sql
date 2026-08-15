BEGIN;

CREATE EXTENSION IF NOT EXISTS pgcrypto;

CREATE TABLE users (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email text NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE device_sessions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash bytea NOT NULL UNIQUE,
    device_name text NOT NULL,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE mail_accounts (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider text NOT NULL CHECK (provider IN ('google', 'microsoft', 'imap')),
    address text NOT NULL,
    display_name text NOT NULL DEFAULT '',
    encrypted_credentials bytea NOT NULL,
    is_default_sender boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (user_id, address)
);

CREATE TABLE contacts (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    display_name text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE contact_identities (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    contact_id uuid NOT NULL REFERENCES contacts(id) ON DELETE CASCADE,
    address text NOT NULL,
    verified_merge boolean NOT NULL DEFAULT false,
    UNIQUE (contact_id, address)
);

CREATE TABLE conversations (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('person', 'group', 'service')),
    display_name text NOT NULL,
    archived boolean NOT NULL DEFAULT false,
    spam boolean NOT NULL DEFAULT false,
    muted boolean NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE conversation_participants (
    conversation_id uuid NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    contact_identity_id uuid NOT NULL REFERENCES contact_identities(id) ON DELETE RESTRICT,
    PRIMARY KEY (conversation_id, contact_identity_id)
);

CREATE TABLE threads (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    conversation_id uuid NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    mail_account_id uuid NOT NULL REFERENCES mail_accounts(id) ON DELETE CASCADE,
    provider_thread_id text,
    subject text NOT NULL,
    normalized_subject text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE NULLS NOT DISTINCT (mail_account_id, provider_thread_id)
);

CREATE TABLE messages (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    thread_id uuid NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
    mail_account_id uuid NOT NULL REFERENCES mail_accounts(id) ON DELETE CASCADE,
    provider_message_id text NOT NULL,
    message_id_header text,
    in_reply_to text,
    reference_headers text[] NOT NULL DEFAULT '{}',
    sender_address text NOT NULL,
    recipient_addresses text[] NOT NULL,
    cc_addresses text[] NOT NULL DEFAULT '{}',
    bcc_addresses text[] NOT NULL DEFAULT '{}',
    subject text NOT NULL,
    text_body text NOT NULL DEFAULT '',
    sanitized_html text,
    encrypted_original_source bytea,
    sent_at timestamptz NOT NULL,
    received_at timestamptz NOT NULL,
    read_state text NOT NULL DEFAULT 'unread' CHECK (read_state IN ('unread', 'read', 'keep')),
    delivery_state text CHECK (delivery_state IN ('waiting', 'sent', 'failed')),
    deleted_at timestamptz,
    search_document tsvector GENERATED ALWAYS AS (
        to_tsvector('simple', coalesce(subject, '') || ' ' || coalesce(text_body, '') || ' ' || coalesce(sender_address, ''))
    ) STORED,
    UNIQUE (mail_account_id, provider_message_id)
);

CREATE INDEX messages_thread_sent_idx ON messages (thread_id, sent_at);
CREATE INDEX messages_search_idx ON messages USING gin (search_document);

CREATE TABLE attachments (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    message_id uuid NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    provider_attachment_id text NOT NULL,
    file_name text NOT NULL,
    content_type text NOT NULL,
    byte_size bigint NOT NULL CHECK (byte_size >= 0),
    content_id text,
    is_inline boolean NOT NULL DEFAULT false,
    UNIQUE (message_id, provider_attachment_id)
);

CREATE TABLE folders (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name text NOT NULL,
    icon text NOT NULL,
    position integer NOT NULL,
    is_system boolean NOT NULL DEFAULT false,
    muted boolean NOT NULL DEFAULT false,
    UNIQUE (user_id, name),
    UNIQUE (user_id, position)
);

CREATE TABLE folder_rules (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    folder_id uuid NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
    field text NOT NULL CHECK (field IN ('account', 'sender', 'sender_domain', 'recipient', 'unread', 'important', 'starred', 'has_attachment', 'provider_label', 'message_category')),
    value text NOT NULL,
    exclude boolean NOT NULL DEFAULT false
);

CREATE TABLE folder_conversations (
    folder_id uuid NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
    conversation_id uuid NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    assignment text NOT NULL CHECK (assignment IN ('include', 'exclude')),
    PRIMARY KEY (folder_id, conversation_id)
);

CREATE TABLE pinned_conversations (
    folder_id uuid NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
    conversation_id uuid NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    position integer NOT NULL,
    PRIMARY KEY (folder_id, conversation_id),
    UNIQUE (folder_id, position)
);

CREATE TABLE drafts (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    mail_account_id uuid NOT NULL REFERENCES mail_accounts(id) ON DELETE CASCADE,
    conversation_id uuid REFERENCES conversations(id) ON DELETE CASCADE,
    thread_id uuid REFERENCES threads(id) ON DELETE CASCADE,
    recipient_addresses text[] NOT NULL DEFAULT '{}',
    cc_addresses text[] NOT NULL DEFAULT '{}',
    bcc_addresses text[] NOT NULL DEFAULT '{}',
    subject text NOT NULL DEFAULT '',
    text_body text NOT NULL DEFAULT '',
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE notification_rules (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    scope text NOT NULL CHECK (scope IN ('account', 'folder', 'conversation', 'sender')),
    scope_id text NOT NULL,
    muted boolean NOT NULL DEFAULT false,
    UNIQUE (user_id, scope, scope_id)
);

CREATE TABLE provider_sync_states (
    mail_account_id uuid PRIMARY KEY REFERENCES mail_accounts(id) ON DELETE CASCADE,
    cursor text,
    last_success_at timestamptz,
    last_error_code text,
    updated_at timestamptz NOT NULL DEFAULT now()
);

COMMIT;
