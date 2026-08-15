WITH ranked AS (
    SELECT id, row_number() OVER (PARTITION BY user_id ORDER BY created_at, id) AS position
    FROM mail_accounts
    WHERE is_default_sender
)
UPDATE mail_accounts SET is_default_sender = false
FROM ranked WHERE mail_accounts.id = ranked.id AND ranked.position > 1;

CREATE UNIQUE INDEX mail_accounts_one_default_sender_idx ON mail_accounts (user_id) WHERE is_default_sender;
