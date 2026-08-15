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

func (actions *ProviderActions) SetReadState(ctx context.Context, userID, messageID, state string) error {
	if state != "read" && state != "unread" && state != "keep" {
		return errInvalid
	}
	var accountID, providerMessageID, providerName string
	err := actions.pool.QueryRow(ctx, `SELECT m.mail_account_id::text, COALESCE(m.provider_message_id, ''), a.provider
		FROM messages m JOIN threads t ON t.id = m.thread_id JOIN conversations c ON c.id = t.conversation_id
		JOIN mail_accounts a ON a.id = m.mail_account_id
		WHERE c.user_id = $1 AND m.id::text = $2 AND m.sender_kind = 'them' AND m.deleted_at IS NULL`, userID, messageID).Scan(
		&accountID, &providerMessageID, &providerName)
	if errors.Is(err, pgx.ErrNoRows) {
		return errNotFound
	}
	if err != nil {
		return fmt.Errorf("load provider message: %w", err)
	}
	if providerMessageID == "" || providerName != "google" {
		return nil
	}
	if state == "read" {
		return actions.provider.ModifyMessages(ctx, accountID, []string{providerMessageID}, nil, []string{"UNREAD"})
	}
	return actions.provider.ModifyMessages(ctx, accountID, []string{providerMessageID}, []string{"UNREAD"}, nil)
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
