CREATE FUNCTION folder_rule_matches(target_conversation uuid, rule_field text, rule_value text)
RETURNS boolean
LANGUAGE sql
STABLE
AS $$
    SELECT CASE rule_field
        WHEN 'account' THEN EXISTS (
            SELECT 1 FROM threads t JOIN mail_accounts a ON a.id = t.mail_account_id
            WHERE t.conversation_id = target_conversation
            AND (a.id::text = rule_value OR lower(a.address) = lower(rule_value))
        )
        WHEN 'sender' THEN EXISTS (
            SELECT 1 FROM messages m JOIN threads t ON t.id = m.thread_id
            WHERE t.conversation_id = target_conversation AND m.deleted_at IS NULL
            AND lower(m.sender_address) = lower(rule_value)
        )
        WHEN 'sender_domain' THEN EXISTS (
            SELECT 1 FROM messages m JOIN threads t ON t.id = m.thread_id
            WHERE t.conversation_id = target_conversation AND m.deleted_at IS NULL
            AND split_part(lower(m.sender_address), '@', 2) = lower(trim(leading '@' FROM rule_value))
        )
        WHEN 'recipient' THEN EXISTS (
            SELECT 1 FROM messages m JOIN threads t ON t.id = m.thread_id,
                unnest(m.recipient_addresses || m.cc_addresses || m.bcc_addresses) address
            WHERE t.conversation_id = target_conversation AND m.deleted_at IS NULL
            AND lower(address) = lower(rule_value)
        )
        WHEN 'unread' THEN (
            lower(rule_value) IN ('true', '1', 'yes')
        ) = EXISTS (
            SELECT 1 FROM messages m JOIN threads t ON t.id = m.thread_id
            WHERE t.conversation_id = target_conversation AND m.deleted_at IS NULL
            AND m.sender_kind = 'them' AND m.read_state <> 'read'
        )
        WHEN 'important' THEN (
            lower(rule_value) IN ('true', '1', 'yes')
        ) = EXISTS (
            SELECT 1 FROM messages m JOIN threads t ON t.id = m.thread_id
            WHERE t.conversation_id = target_conversation AND m.deleted_at IS NULL
            AND 'IMPORTANT' = ANY(m.provider_labels)
        )
        WHEN 'starred' THEN (
            lower(rule_value) IN ('true', '1', 'yes')
        ) = EXISTS (
            SELECT 1 FROM messages m JOIN threads t ON t.id = m.thread_id
            WHERE t.conversation_id = target_conversation AND m.deleted_at IS NULL
            AND 'STARRED' = ANY(m.provider_labels)
        )
        WHEN 'has_attachment' THEN (
            lower(rule_value) IN ('true', '1', 'yes')
        ) = EXISTS (
            SELECT 1 FROM attachments a JOIN messages m ON m.id = a.message_id JOIN threads t ON t.id = m.thread_id
            WHERE t.conversation_id = target_conversation AND m.deleted_at IS NULL
        )
        WHEN 'provider_label' THEN EXISTS (
            SELECT 1 FROM messages m JOIN threads t ON t.id = m.thread_id, unnest(m.provider_labels) label
            WHERE t.conversation_id = target_conversation AND m.deleted_at IS NULL AND lower(label) = lower(rule_value)
        )
        WHEN 'message_category' THEN EXISTS (
            SELECT 1 FROM messages m JOIN threads t ON t.id = m.thread_id, unnest(m.provider_labels) label
            WHERE t.conversation_id = target_conversation AND m.deleted_at IS NULL
            AND lower(replace(label, 'CATEGORY_', '')) = lower(rule_value)
        )
        ELSE false
    END
$$;
