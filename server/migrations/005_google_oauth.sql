ALTER TABLE mail_accounts
    ADD COLUMN provider_subject text;

CREATE UNIQUE INDEX mail_accounts_provider_subject_idx
    ON mail_accounts (user_id, provider, provider_subject)
    WHERE provider_subject IS NOT NULL;

CREATE TABLE oauth_states (
    state_hash bytea PRIMARY KEY,
    binding_hash bytea NOT NULL,
    encrypted_verifier bytea NOT NULL,
    intent text NOT NULL CHECK (intent IN ('login', 'add_account')),
    user_id uuid REFERENCES users(id) ON DELETE CASCADE,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((intent = 'login' AND user_id IS NULL) OR (intent = 'add_account' AND user_id IS NOT NULL))
);

CREATE INDEX oauth_states_expiry_idx ON oauth_states (expires_at);
