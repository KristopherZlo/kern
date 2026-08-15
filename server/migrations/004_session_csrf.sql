ALTER TABLE device_sessions
    ADD COLUMN csrf_token_hash bytea;

UPDATE device_sessions
    SET csrf_token_hash = digest(gen_random_bytes(32), 'sha256')
    WHERE csrf_token_hash IS NULL;

ALTER TABLE device_sessions
    ALTER COLUMN csrf_token_hash SET NOT NULL;

CREATE INDEX device_sessions_user_active_idx
    ON device_sessions (user_id, created_at DESC)
    WHERE revoked_at IS NULL;
