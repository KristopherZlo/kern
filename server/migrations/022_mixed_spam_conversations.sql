-- Correct existing summaries without modifying labels at the email provider.
UPDATE conversations c SET spam =
    EXISTS (SELECT 1 FROM messages m JOIN threads t ON t.id = m.thread_id
        WHERE t.conversation_id = c.id AND m.deleted_at IS NULL AND 'SPAM' = ANY(m.provider_labels))
    AND NOT EXISTS (SELECT 1 FROM messages m JOIN threads t ON t.id = m.thread_id
        WHERE t.conversation_id = c.id AND m.deleted_at IS NULL AND NOT ('SPAM' = ANY(m.provider_labels)))
WHERE EXISTS (SELECT 1 FROM threads t JOIN messages m ON m.thread_id = t.id
    WHERE t.conversation_id = c.id AND m.provider_message_id IS NOT NULL);
