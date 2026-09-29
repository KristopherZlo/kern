ALTER TABLE folder_rules DROP CONSTRAINT folder_rules_field_check;
ALTER TABLE folder_rules ADD CONSTRAINT folder_rules_field_check CHECK (
    field IN ('account', 'sender', 'sender_domain', 'recipient', 'unread', 'important', 'starred', 'has_attachment', 'provider_label', 'message_category', 'automated')
);

CREATE OR REPLACE FUNCTION folder_rule_matches(target_conversation uuid, rule_field text, rule_value text)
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
        WHEN 'unread' THEN (lower(rule_value) IN ('true', '1', 'yes')) = EXISTS (
            SELECT 1 FROM messages m JOIN threads t ON t.id = m.thread_id
            WHERE t.conversation_id = target_conversation AND m.deleted_at IS NULL
            AND m.sender_kind = 'them' AND m.read_state <> 'read'
        )
        WHEN 'important' THEN (lower(rule_value) IN ('true', '1', 'yes')) = EXISTS (
            SELECT 1 FROM messages m JOIN threads t ON t.id = m.thread_id
            WHERE t.conversation_id = target_conversation AND m.deleted_at IS NULL
            AND 'IMPORTANT' = ANY(m.provider_labels)
        )
        WHEN 'starred' THEN (lower(rule_value) IN ('true', '1', 'yes')) = EXISTS (
            SELECT 1 FROM messages m JOIN threads t ON t.id = m.thread_id
            WHERE t.conversation_id = target_conversation AND m.deleted_at IS NULL
            AND 'STARRED' = ANY(m.provider_labels)
        )
        WHEN 'has_attachment' THEN (lower(rule_value) IN ('true', '1', 'yes')) = EXISTS (
            SELECT 1 FROM attachments a JOIN messages m ON m.id = a.message_id JOIN threads t ON t.id = m.thread_id
            WHERE t.conversation_id = target_conversation AND m.deleted_at IS NULL
        )
        WHEN 'automated' THEN (lower(rule_value) IN ('true', '1', 'yes')) = EXISTS (
            SELECT 1 FROM messages m JOIN threads t ON t.id = m.thread_id
            WHERE t.conversation_id = target_conversation AND m.deleted_at IS NULL AND m.automated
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

DELETE FROM folder_conversations fc USING folders f
WHERE fc.folder_id = f.id AND fc.source = 'automatic'
AND f.slug IN ('important', 'people', 'services', 'newsletters');

INSERT INTO folder_rules (folder_id, field, value)
SELECT f.id, defaults.field, defaults.value
FROM folders f
JOIN (VALUES
    ('important', 'important', 'true'),
    ('people', 'automated', 'false'),
    ('services', 'automated', 'true'),
    ('services', 'message_category', 'updates'),
    ('newsletters', 'message_category', 'promotions')
) defaults(slug, field, value) ON defaults.slug = f.slug
WHERE NOT EXISTS (SELECT 1 FROM folder_rules r WHERE r.folder_id = f.id);
