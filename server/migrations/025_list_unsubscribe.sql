ALTER TABLE messages
    ADD COLUMN unsubscribe_url text NOT NULL DEFAULT '' CHECK (unsubscribe_url = '' OR unsubscribe_url LIKE 'https://%'),
    ADD COLUMN one_click_unsubscribe boolean NOT NULL DEFAULT false;

-- Re-import Gmail headers in bounded passes so existing newsletters gain unsubscribe actions.
UPDATE provider_sync_states SET backfill_page_token = '', history_complete = false
WHERE mail_account_id IN (SELECT id FROM mail_accounts WHERE provider = 'google');
