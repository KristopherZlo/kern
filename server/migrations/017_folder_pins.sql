INSERT INTO pinned_conversations (folder_id, conversation_id, position)
SELECT f.id, c.id, row_number() OVER (PARTITION BY f.id ORDER BY c.updated_at DESC, c.id) - 1
FROM conversations c
JOIN folders f ON f.user_id = c.user_id AND f.slug = 'all'
WHERE c.pinned
ON CONFLICT (folder_id, conversation_id) DO NOTHING;
