CREATE TABLE read_state_jobs (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    generation uuid NOT NULL DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    mail_account_id uuid NOT NULL REFERENCES mail_accounts(id) ON DELETE CASCADE,
    message_id uuid NOT NULL UNIQUE REFERENCES messages(id) ON DELETE CASCADE,
    provider_message_id text NOT NULL,
    desired_state text NOT NULL CHECK (desired_state IN ('read', 'unread', 'keep')),
    state text NOT NULL DEFAULT 'waiting' CHECK (state IN ('waiting', 'sending')),
    attempt_count integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_error text,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX read_state_jobs_ready_idx ON read_state_jobs (next_attempt_at, created_at)
    WHERE state = 'waiting';
