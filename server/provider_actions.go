package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type ProviderActions struct {
	pool     *pgxpool.Pool
	provider MailProvider
}

func NewProviderActions(pool *pgxpool.Pool, provider MailProvider) *ProviderActions {
	return &ProviderActions{pool: pool, provider: provider}
}

func (actions *ProviderActions) GetOriginal(ctx context.Context, userID, messageID string) ([]byte, error) {
	var accountID, providerMessageID, providerName string
	err := actions.pool.QueryRow(ctx, `SELECT m.mail_account_id::text, COALESCE(m.provider_message_id, ''), a.provider
		FROM messages m JOIN threads t ON t.id = m.thread_id JOIN conversations c ON c.id = t.conversation_id
		JOIN mail_accounts a ON a.id = m.mail_account_id
		WHERE c.user_id = $1 AND m.id::text = $2 AND m.deleted_at IS NULL`, userID, messageID).Scan(
		&accountID, &providerMessageID, &providerName)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load original message source: %w", err)
	}
	if providerName != "google" || providerMessageID == "" {
		return nil, errInvalid
	}
	return actions.provider.GetOriginal(ctx, accountID, providerMessageID)
}

func (actions *ProviderActions) GetAttachment(ctx context.Context, userID, attachmentID string) (AttachmentDownload, error) {
	var result AttachmentDownload
	var accountID, providerMessageID, providerAttachmentID, providerName string
	var localData []byte
	var hasUpload bool
	var expectedSize int64
	err := actions.pool.QueryRow(ctx, `SELECT a.file_name, a.content_type, a.byte_size, m.mail_account_id::text,
		COALESCE(m.provider_message_id, ''), a.provider_attachment_id, ma.provider, a.upload_id IS NOT NULL, u.content, a.is_inline
		FROM attachments a JOIN messages m ON m.id = a.message_id JOIN threads t ON t.id = m.thread_id
		JOIN conversations c ON c.id = t.conversation_id JOIN mail_accounts ma ON ma.id = m.mail_account_id
		LEFT JOIN attachment_uploads u ON u.id = a.upload_id
		WHERE c.user_id = $1 AND a.id::text = $2 AND m.deleted_at IS NULL`, userID, attachmentID).Scan(
		&result.Name, &result.Type, &expectedSize, &accountID, &providerMessageID, &providerAttachmentID, &providerName, &hasUpload, &localData, &result.Inline)
	if errors.Is(err, pgx.ErrNoRows) {
		err = actions.pool.QueryRow(ctx, `SELECT file_name, content_type, content, is_inline FROM attachment_uploads u
			WHERE user_id::text = $1 AND id::text = $2 AND (expires_at > now() OR EXISTS (
				SELECT 1 FROM drafts d WHERE d.user_id = u.user_id AND u.id = ANY(d.attachment_upload_ids)
			))`, userID, attachmentID).Scan(&result.Name, &result.Type, &result.Data, &result.Inline)
		if errors.Is(err, pgx.ErrNoRows) {
			return AttachmentDownload{}, errNotFound
		}
		if err != nil {
			return AttachmentDownload{}, fmt.Errorf("load temporary attachment: %w", err)
		}
		return result, nil
	}
	if err != nil {
		return AttachmentDownload{}, fmt.Errorf("load attachment source: %w", err)
	}
	if hasUpload {
		if int64(len(localData)) != expectedSize {
			return AttachmentDownload{}, errNotFound
		}
		result.Data = localData
		return result, nil
	}
	if providerName != "google" || providerMessageID == "" || providerAttachmentID == "" {
		return AttachmentDownload{}, errInvalid
	}
	result.Data, err = actions.provider.GetAttachment(ctx, accountID, providerMessageID, providerAttachmentID)
	if err != nil {
		return AttachmentDownload{}, err
	}
	if int64(len(result.Data)) != expectedSize {
		return AttachmentDownload{}, fmt.Errorf("provider attachment size does not match metadata")
	}
	return result, nil
}

func (actions *ProviderActions) SetReadState(ctx context.Context, userID, messageID, state string) error {
	return actions.SetReadStates(ctx, userID, []string{messageID}, state)
}

func (actions *ProviderActions) SetReadStates(ctx context.Context, userID string, messageIDs []string, state string) error {
	if state != "read" && state != "unread" && state != "keep" {
		return errInvalid
	}
	if len(messageIDs) == 0 || len(messageIDs) > 1000 {
		return errInvalid
	}
	rows, err := actions.pool.Query(ctx, `SELECT m.mail_account_id::text, COALESCE(m.provider_message_id, ''), a.provider
		FROM messages m JOIN threads t ON t.id = m.thread_id JOIN conversations c ON c.id = t.conversation_id
		JOIN mail_accounts a ON a.id = m.mail_account_id
		WHERE c.user_id = $1 AND m.id::text = ANY($2::text[]) AND m.sender_kind = 'them' AND m.deleted_at IS NULL
		ORDER BY m.mail_account_id, m.id`, userID, messageIDs)
	if err != nil {
		return fmt.Errorf("load provider messages: %w", err)
	}
	defer rows.Close()
	messagesByAccount := make(map[string][]string)
	found := 0
	for rows.Next() {
		var accountID, providerMessageID, providerName string
		if err := rows.Scan(&accountID, &providerMessageID, &providerName); err != nil {
			return fmt.Errorf("scan provider messages: %w", err)
		}
		found++
		if providerMessageID != "" && providerName == "google" {
			messagesByAccount[accountID] = append(messagesByAccount[accountID], providerMessageID)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load provider messages: %w", err)
	}
	if found != len(messageIDs) {
		return errNotFound
	}
	for accountID, ids := range messagesByAccount {
		addLabels, removeLabels := []string{"UNREAD"}, []string(nil)
		if state == "read" {
			addLabels, removeLabels = nil, []string{"UNREAD"}
		}
		if err := actions.provider.ModifyMessages(ctx, accountID, ids, addLabels, removeLabels); err != nil {
			return err
		}
	}
	return nil
}

func (actions *ProviderActions) PatchConversation(ctx context.Context, userID, conversationID string, patch ConversationPatch) error {
	if patch.Archived == nil && patch.Spam == nil {
		return nil
	}
	rows, err := actions.pool.Query(ctx, `SELECT m.mail_account_id::text, m.provider_message_id
		FROM messages m JOIN threads t ON t.id = m.thread_id JOIN conversations c ON c.id = t.conversation_id
		JOIN mail_accounts a ON a.id = m.mail_account_id
		WHERE c.user_id = $1 AND c.id::text = $2 AND m.provider_message_id IS NOT NULL
		AND m.deleted_at IS NULL AND a.provider = 'google' ORDER BY m.mail_account_id, m.id`, userID, conversationID)
	if err != nil {
		return fmt.Errorf("load provider conversation: %w", err)
	}
	defer rows.Close()
	messagesByAccount := make(map[string][]string)
	for rows.Next() {
		var accountID, providerMessageID string
		if err := rows.Scan(&accountID, &providerMessageID); err != nil {
			return fmt.Errorf("scan provider conversation: %w", err)
		}
		messagesByAccount[accountID] = append(messagesByAccount[accountID], providerMessageID)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load provider conversation: %w", err)
	}
	addLabels, removeLabels := conversationLabelChanges(patch)
	for accountID, messageIDs := range messagesByAccount {
		for start := 0; start < len(messageIDs); start += 1000 {
			end := min(start+1000, len(messageIDs))
			if err := actions.provider.ModifyMessages(ctx, accountID, messageIDs[start:end], addLabels, removeLabels); err != nil {
				return err
			}
		}
	}
	return nil
}

func conversationLabelChanges(patch ConversationPatch) ([]string, []string) {
	add := make(map[string]bool)
	remove := make(map[string]bool)
	if patch.Archived != nil {
		if *patch.Archived {
			remove["INBOX"] = true
		} else {
			add["INBOX"] = true
		}
	}
	if patch.Spam != nil {
		if *patch.Spam {
			add["SPAM"] = true
			remove["INBOX"] = true
		} else {
			remove["SPAM"] = true
			if patch.Archived == nil || !*patch.Archived {
				add["INBOX"] = true
			}
		}
	}
	for label := range add {
		delete(remove, label)
	}
	return mapKeys(add), mapKeys(remove)
}
