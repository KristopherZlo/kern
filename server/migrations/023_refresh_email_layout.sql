-- Re-import stored Gmail HTML with the updated layout sanitizer in bounded sync passes.
UPDATE provider_sync_states SET backfill_page_token = '', history_complete = false
WHERE mail_account_id IN (SELECT id FROM mail_accounts WHERE provider = 'google');
