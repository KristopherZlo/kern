DELETE FROM drafts older
USING drafts newer
WHERE older.user_id = newer.user_id
  AND older.conversation_id IS NULL
  AND newer.conversation_id IS NULL
  AND (older.updated_at, older.id) < (newer.updated_at, newer.id);

CREATE UNIQUE INDEX drafts_user_standalone_idx
    ON drafts (user_id)
    WHERE conversation_id IS NULL;
