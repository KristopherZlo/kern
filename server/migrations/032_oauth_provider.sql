ALTER TABLE oauth_states
    ADD COLUMN provider text NOT NULL DEFAULT 'google'
    CHECK (provider IN ('google', 'microsoft'));

ALTER TABLE oauth_states
    ALTER COLUMN provider DROP DEFAULT;
