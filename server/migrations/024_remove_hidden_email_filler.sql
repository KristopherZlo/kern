-- Re-import Gmail HTML so hidden preheaders do not become visible message text.
UPDATE provider_sync_states SET backfill_page_token = '', history_complete = false
WHERE mail_account_id IN (SELECT id FROM mail_accounts WHERE provider = 'google');
