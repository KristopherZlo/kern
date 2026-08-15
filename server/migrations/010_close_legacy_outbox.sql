UPDATE outbox
SET state = 'failed', last_error_code = 'missing_message', updated_at = now()
WHERE state IN ('waiting', 'sending') AND message_id IS NULL;
