package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	defaultFullSyncMessages = 100
	maxFullSyncMessages     = 200
)

type MailSyncer struct {
	pool         *pgxpool.Pool
	provider     MailProvider
	providerName string
	store        *PostgresStore
	logger       *slog.Logger
	notifier     PushNotifier
	messageLimit int
	requests     chan string
}

func NewGmailSyncer(pool *pgxpool.Pool, provider MailProvider, store *PostgresStore, logger *slog.Logger, notifier PushNotifier, messageLimit int) *MailSyncer {
	return NewMailSyncer(pool, provider, "google", store, logger, notifier, messageLimit)
}

func NewMailSyncer(pool *pgxpool.Pool, provider MailProvider, providerName string, store *PostgresStore, logger *slog.Logger, notifier PushNotifier, messageLimit int) *MailSyncer {
	if messageLimit <= 0 || messageLimit > maxFullSyncMessages {
		messageLimit = defaultFullSyncMessages
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &MailSyncer{pool: pool, provider: provider, providerName: providerName, store: store, logger: logger, notifier: notifier, messageLimit: messageLimit,
		requests: make(chan string, 32)}
}

func (syncer *MailSyncer) Trigger(accountID string) {
	if accountID == "" {
		return
	}
	select {
	case syncer.requests <- accountID:
	default:
	}
}

func (syncer *MailSyncer) Run(ctx context.Context, interval time.Duration) {
	if interval < time.Minute {
		interval = 2 * time.Minute
	}
	syncer.syncAll(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case accountID := <-syncer.requests:
			if err := syncer.SyncAccount(ctx, accountID); err != nil && !errors.Is(err, context.Canceled) {
				syncer.logger.Warn("Mail synchronization failed", "provider", syncer.providerName, "account_id", accountID, "error", err)
			}
		case <-ticker.C:
			syncer.syncAll(ctx)
		}
	}
}

func (syncer *MailSyncer) syncAll(ctx context.Context) {
	rows, err := syncer.pool.Query(ctx, `SELECT id::text FROM mail_accounts
		WHERE provider = $1 AND encrypted_credentials IS NOT NULL ORDER BY id`, syncer.providerName)
	if err != nil {
		syncer.logger.Error("Mail account scan failed", "provider", syncer.providerName, "error", err)
		return
	}
	accountIDs := make([]string, 0)
	for rows.Next() {
		var accountID string
		if err := rows.Scan(&accountID); err != nil {
			syncer.logger.Error("Mail account scan failed", "provider", syncer.providerName, "error", err)
			rows.Close()
			return
		}
		accountIDs = append(accountIDs, accountID)
	}
	if err := rows.Err(); err != nil {
		syncer.logger.Error("Mail account scan failed", "provider", syncer.providerName, "error", err)
	}
	rows.Close()
	for _, accountID := range accountIDs {
		if err := syncer.SyncAccount(ctx, accountID); err != nil && !errors.Is(err, context.Canceled) {
			syncer.logger.Warn("Mail synchronization failed", "provider", syncer.providerName, "account_id", accountID, "error", err)
		}
	}
}

func (syncer *MailSyncer) SyncAccount(ctx context.Context, accountID string) error {
	connection, err := syncer.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire mail provider sync lock: %w", err)
	}
	defer connection.Release()
	var locked bool
	if err := connection.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended($1, 0))", accountID).Scan(&locked); err != nil {
		return fmt.Errorf("lock mail provider account: %w", err)
	}
	if !locked {
		return nil
	}
	defer func() {
		unlockContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = connection.Exec(unlockContext, "SELECT pg_advisory_unlock(hashtextextended($1, 0))", accountID)
	}()
	userID, address, cursor, err := syncAccountState(ctx, connection, accountID, syncer.providerName)
	if err != nil {
		return err
	}
	if cursor == "" {
		err = syncer.fullSync(ctx, userID, accountID, address)
	} else {
		err = syncer.partialSync(ctx, userID, accountID, address, cursor)
		if errors.Is(err, errProviderCursor) {
			err = syncer.fullSync(ctx, userID, accountID, address)
		} else if err == nil {
			err = syncer.backfill(ctx, userID, accountID, address)
			if err == nil {
				err = syncer.reconcileFullSync(ctx, userID, accountID)
			}
		}
	}
	if err != nil {
		code := syncErrorCode(err)
		_, _ = syncer.pool.Exec(ctx, `INSERT INTO provider_sync_states (mail_account_id, last_error_code)
			VALUES ($1, $2) ON CONFLICT (mail_account_id) DO UPDATE SET last_error_code = EXCLUDED.last_error_code, updated_at = now()`,
			accountID, code)
		return err
	}
	syncer.syncContactAvatars(ctx, userID, accountID)
	syncer.store.publish(userID, Event{Type: "account.synchronized", ID: accountID})
	return nil
}

func (syncer *MailSyncer) syncContactAvatars(ctx context.Context, userID, accountID string) {
	provider, ok := syncer.provider.(ContactAvatarProvider)
	if !ok {
		return
	}
	var recent bool
	if err := syncer.pool.QueryRow(ctx, `SELECT COALESCE(contact_photos_synced_at > now() - interval '24 hours', false)
		FROM provider_sync_states WHERE mail_account_id = $1`, accountID).Scan(&recent); err != nil || recent {
		return
	}
	avatars, err := provider.ContactAvatars(ctx, accountID)
	if err != nil {
		if errors.Is(err, errProviderContacts) {
			_, _ = syncer.pool.Exec(ctx, `UPDATE provider_sync_states SET contact_photos_synced_at = now() WHERE mail_account_id = $1`, accountID)
		}
		return
	}
	transaction, err := syncer.pool.Begin(ctx)
	if err != nil {
		return
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	for address, avatarURL := range avatars {
		if _, err := transaction.Exec(ctx, `UPDATE contacts contact SET avatar_url = $3
			FROM contact_identities identity WHERE identity.contact_id = contact.id AND contact.user_id = $1
			AND lower(identity.address) = lower($2)`, userID, address, avatarURL); err != nil {
			return
		}
	}
	if _, err := transaction.Exec(ctx, `UPDATE provider_sync_states SET contact_photos_synced_at = now() WHERE mail_account_id = $1`, accountID); err != nil {
		return
	}
	_ = transaction.Commit(ctx)
}

func syncAccountState(ctx context.Context, connection *pgxpool.Conn, accountID, providerName string) (string, string, string, error) {
	var userID, address, cursor string
	err := connection.QueryRow(ctx, `SELECT a.user_id::text, lower(a.address), COALESCE(s.cursor, '')
		FROM mail_accounts a LEFT JOIN provider_sync_states s ON s.mail_account_id = a.id
		WHERE a.id::text = $1 AND a.provider = $2 AND a.encrypted_credentials IS NOT NULL`, accountID, providerName).Scan(&userID, &address, &cursor)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", errNotFound
	}
	if err != nil {
		return "", "", "", fmt.Errorf("load mail provider sync state: %w", err)
	}
	return userID, address, cursor, nil
}

func (syncer *MailSyncer) fullSync(ctx context.Context, userID, accountID, accountAddress string) error {
	profile, err := syncer.provider.Profile(ctx, accountID)
	if err != nil {
		return err
	}
	if profile.HistoryID == "" {
		return errors.New("mail provider returned an empty history cursor")
	}
	var generation string
	if err := syncer.pool.QueryRow(ctx, `INSERT INTO provider_sync_states (mail_account_id, cursor, full_sync_generation)
		VALUES ($1, $2, gen_random_uuid()) ON CONFLICT (mail_account_id) DO UPDATE SET cursor = EXCLUDED.cursor,
		backfill_page_token = '', history_complete = false, full_sync_generation = gen_random_uuid()
		RETURNING full_sync_generation::text`, accountID, profile.HistoryID).Scan(&generation); err != nil {
		return fmt.Errorf("start mail provider import: %w", err)
	}
	if err := syncer.backfillGeneration(ctx, userID, accountID, accountAddress, generation); err != nil {
		return err
	}
	var cursor string
	if err := syncer.pool.QueryRow(ctx, `SELECT cursor FROM provider_sync_states WHERE mail_account_id = $1`, accountID).Scan(&cursor); err != nil {
		return fmt.Errorf("load mail cursor after import: %w", err)
	}
	if err := syncer.partialSyncGeneration(ctx, userID, accountID, accountAddress, cursor, generation); err != nil {
		return err
	}
	return syncer.reconcileFullSync(ctx, userID, accountID)
}

func (syncer *MailSyncer) backfill(ctx context.Context, userID, accountID, accountAddress string) error {
	var generation string
	var complete bool
	if err := syncer.pool.QueryRow(ctx, `SELECT COALESCE(full_sync_generation::text, ''), history_complete
		FROM provider_sync_states WHERE mail_account_id = $1`, accountID).Scan(&generation, &complete); err != nil {
		return fmt.Errorf("load mail provider import generation: %w", err)
	}
	if generation == "" && !complete {
		if err := syncer.pool.QueryRow(ctx, `UPDATE provider_sync_states SET full_sync_generation = gen_random_uuid(),
			backfill_page_token = '', updated_at = now() WHERE mail_account_id = $1
			RETURNING full_sync_generation::text`, accountID).Scan(&generation); err != nil {
			return fmt.Errorf("restart mail provider import generation: %w", err)
		}
	}
	return syncer.backfillGeneration(ctx, userID, accountID, accountAddress, generation)
}

func (syncer *MailSyncer) backfillGeneration(ctx context.Context, userID, accountID, accountAddress, generation string) error {
	var pageToken string
	var complete bool
	if err := syncer.pool.QueryRow(ctx, `SELECT backfill_page_token, history_complete FROM provider_sync_states
		WHERE mail_account_id = $1`, accountID).Scan(&pageToken, &complete); err != nil {
		return fmt.Errorf("load mail provider import progress: %w", err)
	}
	if complete {
		return nil
	}
	remaining := syncer.messageLimit
	for remaining > 0 {
		pageSize := min(remaining, 100)
		page, err := syncer.provider.ListMessages(ctx, accountID, pageToken, pageSize)
		if err != nil {
			return err
		}
		for _, reference := range page.Messages {
			if err := syncer.fetchAndSave(ctx, userID, accountID, accountAddress, reference.ID, false, generation); err != nil {
				return err
			}
			remaining--
		}
		complete = page.NextPageToken == ""
		if !complete && page.NextPageToken == pageToken {
			return errors.New("mail provider import did not advance")
		}
		syncCursor := ""
		if complete {
			syncCursor = page.SyncCursor
		}
		// Commit the page only after every message is stored. A failed page can be replayed safely.
		if _, err := syncer.pool.Exec(ctx, `UPDATE provider_sync_states SET backfill_page_token = $2,
			history_complete = $3, cursor = CASE WHEN $4 = '' THEN cursor ELSE $4 END,
			updated_at = now() WHERE mail_account_id = $1`, accountID, page.NextPageToken, complete, syncCursor); err != nil {
			return fmt.Errorf("save mail provider import progress: %w", err)
		}
		if complete {
			return nil
		}
		pageToken = page.NextPageToken
	}
	return nil
}

func (syncer *MailSyncer) partialSync(ctx context.Context, userID, accountID, accountAddress, cursor string) error {
	var generation string
	if err := syncer.pool.QueryRow(ctx, `SELECT COALESCE(full_sync_generation::text, '') FROM provider_sync_states
		WHERE mail_account_id = $1`, accountID).Scan(&generation); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("load mail provider import generation: %w", err)
	}
	return syncer.partialSyncGeneration(ctx, userID, accountID, accountAddress, cursor, generation)
}

func (syncer *MailSyncer) partialSyncGeneration(ctx context.Context, userID, accountID, accountAddress, cursor, generation string) error {
	pageToken := ""
	lastCursor := cursor
	for {
		page, err := syncer.provider.ListHistory(ctx, accountID, cursor, pageToken)
		if err != nil {
			return err
		}
		for _, messageID := range page.ChangedIDs {
			if err := syncer.fetchAndSave(ctx, userID, accountID, accountAddress, messageID, true, generation); err != nil {
				return err
			}
		}
		for _, messageID := range page.DeletedIDs {
			if err := syncer.deleteMessage(ctx, userID, accountID, messageID); err != nil {
				return err
			}
		}
		if page.HistoryID != "" {
			lastCursor = page.HistoryID
		}
		if page.NextPageToken == "" {
			break
		}
		pageToken = page.NextPageToken
	}
	return syncer.saveCursor(ctx, accountID, lastCursor)
}

func (syncer *MailSyncer) fetchAndSave(ctx context.Context, userID, accountID, accountAddress, messageID string, notify bool, generation string) error {
	var existed bool
	if err := syncer.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM messages
		WHERE mail_account_id = $1 AND provider_message_id = $2 AND deleted_at IS NULL)`, accountID, messageID).Scan(&existed); err != nil {
		return fmt.Errorf("check synchronized message: %w", err)
	}
	if existed && !notify && generation != "" {
		if _, err := syncer.pool.Exec(ctx, `UPDATE messages SET full_sync_generation = $3
			WHERE mail_account_id = $1 AND provider_message_id = $2 AND deleted_at IS NULL`, accountID, messageID, generation); err != nil {
			return fmt.Errorf("mark existing mail provider message as present: %w", err)
		}
		return nil
	}
	message, err := syncer.provider.GetMessage(ctx, accountID, messageID)
	if errors.Is(err, errNotFound) {
		return syncer.deleteMessage(ctx, userID, accountID, messageID)
	}
	if err != nil {
		return err
	}
	if err := syncer.hydrateExternalBodies(ctx, accountID, &message); err != nil {
		return err
	}
	if generation != "" {
		if _, err := syncer.pool.Exec(ctx, `UPDATE messages SET full_sync_generation = $3
			WHERE mail_account_id = $1 AND provider_message_id = $2`, accountID, messageID, generation); err != nil {
			return fmt.Errorf("mark mail provider message as present: %w", err)
		}
	}
	parsed, err := ParseProviderMessage(message)
	if errors.Is(err, errInvalid) {
		syncer.logger.Warn("mail provider message was skipped", "account_id", accountID, "provider_message_id", messageID)
		return nil
	}
	if err != nil {
		return err
	}
	conversationID, err := syncer.saveMessage(ctx, userID, accountID, accountAddress, parsed)
	if err != nil {
		return err
	}
	if generation != "" {
		if _, err := syncer.pool.Exec(ctx, `UPDATE messages SET full_sync_generation = $3
			WHERE mail_account_id = $1 AND provider_message_id = $2`, accountID, messageID, generation); err != nil {
			return fmt.Errorf("mark synchronized mail provider message as present: %w", err)
		}
	}
	syncer.store.publish(userID, Event{Type: "message.synchronized", ID: conversationID})
	if notify && !existed && syncer.notifier != nil && shouldNotifyMessage(parsed, accountAddress) {
		syncer.notifier.Trigger(PushNotification{UserID: userID, ConversationID: conversationID,
			Title: displayAuthor(parsed), Subject: parsed.Subject, Account: accountAddress})
	}
	return nil
}

func (syncer *MailSyncer) hydrateExternalBodies(ctx context.Context, accountID string, message *ProviderMessage) error {
	var hydrate func(*ProviderPart) error
	hydrate = func(part *ProviderPart) error {
		mimeType := strings.ToLower(part.MimeType)
		disposition := strings.ToLower(headerValue(part.Headers, "Content-Disposition"))
		if part.Filename == "" && !strings.HasPrefix(disposition, "attachment") &&
			(mimeType == "text/plain" || mimeType == "text/html") && part.Body.Data == "" && part.Body.AttachmentID != "" {
			if part.Body.Size < 0 || part.Body.Size > maxStoredBodyBytes {
				return nil
			}
			data, err := syncer.provider.GetAttachment(ctx, accountID, message.ID, part.Body.AttachmentID)
			if err != nil {
				return err
			}
			if int64(len(data)) != part.Body.Size || len(data) > maxStoredBodyBytes {
				return errors.New("mail provider body size does not match metadata")
			}
			part.Body.Data = base64.RawURLEncoding.EncodeToString(data)
			part.Body.AttachmentID = ""
		}
		for index := range part.Parts {
			if err := hydrate(&part.Parts[index]); err != nil {
				return err
			}
		}
		return nil
	}
	return hydrate(&message.Payload)
}

func (syncer *MailSyncer) reconcileFullSync(ctx context.Context, userID, accountID string) error {
	transaction, err := syncer.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("start mail provider reconciliation: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	var generation string
	var complete bool
	if err := transaction.QueryRow(ctx, `SELECT COALESCE(full_sync_generation::text, ''), history_complete
		FROM provider_sync_states WHERE mail_account_id = $1 FOR UPDATE`, accountID).Scan(&generation, &complete); err != nil {
		return fmt.Errorf("load mail provider reconciliation: %w", err)
	}
	if generation == "" || !complete {
		return transaction.Commit(ctx)
	}
	rows, err := transaction.Query(ctx, `UPDATE messages m SET deleted_at = now()
		FROM threads t, conversations c WHERE m.thread_id = t.id AND t.conversation_id = c.id
		AND c.user_id = $1 AND m.mail_account_id = $2 AND m.provider_message_id IS NOT NULL
		AND m.deleted_at IS NULL AND m.full_sync_generation IS DISTINCT FROM $3::uuid
		RETURNING c.id::text`, userID, accountID, generation)
	if err != nil {
		return fmt.Errorf("reconcile removed mail provider messages: %w", err)
	}
	conversationIDs := make(map[string]bool)
	for rows.Next() {
		var conversationID string
		if err := rows.Scan(&conversationID); err != nil {
			rows.Close()
			return fmt.Errorf("read reconciled mail provider conversation: %w", err)
		}
		conversationIDs[conversationID] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("read reconciled mail provider conversations: %w", err)
	}
	rows.Close()
	for conversationID := range conversationIDs {
		if err := refreshConversationState(ctx, transaction, userID, conversationID); err != nil {
			return err
		}
	}
	if _, err := transaction.Exec(ctx, `UPDATE provider_sync_states SET full_sync_generation = NULL, updated_at = now()
		WHERE mail_account_id = $1 AND full_sync_generation = $2`, accountID, generation); err != nil {
		return fmt.Errorf("finish mail provider reconciliation: %w", err)
	}
	if err := transaction.Commit(ctx); err != nil {
		return fmt.Errorf("commit mail provider reconciliation: %w", err)
	}
	return nil
}

func shouldNotifyMessage(message ParsedMessage, accountAddress string) bool {
	return !strings.EqualFold(message.SenderAddress, accountAddress) && containsString(message.Labels, "INBOX") &&
		containsString(message.Labels, "UNREAD") && !containsString(message.Labels, "SPAM") &&
		!containsString(message.Labels, "TRASH") && !containsString(message.Labels, "CATEGORY_PROMOTIONS")
}

func (syncer *MailSyncer) saveMessage(ctx context.Context, userID, accountID, accountAddress string, message ParsedMessage) (string, error) {
	transaction, err := syncer.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("start mail provider message save: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	var conversationID, threadID, localMessageID string
	if strings.EqualFold(message.SenderAddress, accountAddress) && message.MessageID != "" {
		err = transaction.QueryRow(ctx, `SELECT c.id::text, t.id::text, m.id::text FROM messages m
			JOIN threads t ON t.id = m.thread_id JOIN conversations c ON c.id = t.conversation_id
			WHERE c.user_id = $1 AND m.mail_account_id = $2 AND m.message_id_header = $3
			AND m.sender_kind = 'you' AND m.provider_message_id IS NULL AND m.deleted_at IS NULL
			ORDER BY m.sent_at DESC LIMIT 1 FOR UPDATE OF m, t`, userID, accountID, message.MessageID).Scan(
			&conversationID, &threadID, &localMessageID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("find local outgoing message: %w", err)
		}
	}
	if localMessageID != "" {
		if _, err := transaction.Exec(ctx, `UPDATE threads SET provider_thread_id = COALESCE(provider_thread_id, $2),
			subject = $3, normalized_subject = lower($3) WHERE id = $1`, threadID, message.ProviderThreadID, message.Subject); err != nil {
			return "", fmt.Errorf("reconcile mail provider thread: %w", err)
		}
	} else {
		conversationID, err = resolveSyncConversation(ctx, transaction, userID, accountID, accountAddress, message)
		if err != nil {
			return "", err
		}
		err = transaction.QueryRow(ctx, `INSERT INTO threads (conversation_id, mail_account_id, provider_thread_id, subject, normalized_subject)
			VALUES ($1, $2, $3, $4, lower($4))
			ON CONFLICT (mail_account_id, provider_thread_id) WHERE provider_thread_id IS NOT NULL
			DO UPDATE SET subject = EXCLUDED.subject, normalized_subject = EXCLUDED.normalized_subject
			RETURNING id::text`, conversationID, accountID, message.ProviderThreadID, message.Subject).Scan(&threadID)
		if err != nil {
			return "", fmt.Errorf("save mail provider thread: %w", err)
		}
	}
	readState := "read"
	if containsString(message.Labels, "UNREAD") {
		readState = "unread"
	}
	senderKind := "them"
	if strings.EqualFold(message.SenderAddress, accountAddress) {
		senderKind = "you"
		readState = "read"
	}
	deleted := containsString(message.Labels, "TRASH")
	var messageID string
	if localMessageID != "" {
		messageID = localMessageID
		_, err = transaction.Exec(ctx, `UPDATE messages SET thread_id = $2, provider_message_id = $3,
			message_id_header = NULLIF($4, ''), in_reply_to = NULLIF($5, ''), reference_headers = COALESCE($6, '{}'::text[]),
			sender_address = $7, recipient_addresses = COALESCE($8, '{}'::text[]), cc_addresses = COALESCE($9, '{}'::text[]), bcc_addresses = COALESCE($10, '{}'::text[]),
			subject = $11, text_body = $12, sanitized_html = NULLIF($13, ''), sent_at = $14, received_at = $15,
			read_state = $16, delivery_state = 'sent', sender_kind = $17, author_name = $18,
			provider_labels = COALESCE($19, '{}'::text[]), automated = $20, unsubscribe_url = $21, one_click_unsubscribe = $22,
			deleted_at = CASE WHEN $23 THEN now() END
			WHERE id = $1`, messageID, threadID, message.ProviderID, message.MessageID, message.InReplyTo, message.References,
			message.SenderAddress, message.Recipients, message.CC, message.BCC, message.Subject, message.Text, message.HTML,
			message.SentAt, message.ReceivedAt, readState, senderKind, displayAuthor(message), message.Labels, message.Automated,
			message.UnsubscribeURL, message.OneClick, deleted)
	} else {
		err = transaction.QueryRow(ctx, `INSERT INTO messages (
		thread_id, mail_account_id, provider_message_id, message_id_header, in_reply_to, reference_headers,
		sender_address, recipient_addresses, cc_addresses, bcc_addresses, subject, text_body, sanitized_html,
		sent_at, received_at, read_state, sender_kind, author_name, provider_labels, automated,
		unsubscribe_url, one_click_unsubscribe, deleted_at
	) VALUES ($1, $2, $3, NULLIF($4, ''), NULLIF($5, ''), $6, $7, $8, $9, $10, $11, $12, NULLIF($13, ''),
		$14, $15, $16, $17, $18, $19, $20, $21, $22, CASE WHEN $23 THEN now() END)
	ON CONFLICT (mail_account_id, provider_message_id) WHERE provider_message_id IS NOT NULL DO UPDATE SET
		thread_id = EXCLUDED.thread_id, message_id_header = EXCLUDED.message_id_header, in_reply_to = EXCLUDED.in_reply_to,
		reference_headers = EXCLUDED.reference_headers, sender_address = EXCLUDED.sender_address,
		recipient_addresses = EXCLUDED.recipient_addresses, cc_addresses = EXCLUDED.cc_addresses,
		bcc_addresses = EXCLUDED.bcc_addresses, subject = EXCLUDED.subject, text_body = EXCLUDED.text_body,
		sanitized_html = EXCLUDED.sanitized_html, sent_at = EXCLUDED.sent_at, received_at = EXCLUDED.received_at,
		read_state = CASE WHEN messages.read_state = 'keep' THEN 'keep' ELSE EXCLUDED.read_state END,
		sender_kind = EXCLUDED.sender_kind, author_name = EXCLUDED.author_name, provider_labels = EXCLUDED.provider_labels,
		automated = EXCLUDED.automated, unsubscribe_url = EXCLUDED.unsubscribe_url,
		one_click_unsubscribe = EXCLUDED.one_click_unsubscribe, deleted_at = EXCLUDED.deleted_at
	RETURNING id::text`, threadID, accountID, message.ProviderID, message.MessageID, message.InReplyTo, message.References,
			message.SenderAddress, message.Recipients, message.CC, message.BCC, message.Subject, message.Text, message.HTML,
			message.SentAt, message.ReceivedAt, readState, senderKind, displayAuthor(message), message.Labels, message.Automated,
			message.UnsubscribeURL, message.OneClick, deleted).Scan(&messageID)
	}
	if err != nil {
		return "", fmt.Errorf("save mail provider message: %w", err)
	}
	if localMessageID != "" {
		if _, err := transaction.Exec(ctx, `WITH matched AS (
			UPDATE outbox SET state = 'sent', provider_message_id = $2, last_error_code = NULL, updated_at = now()
			WHERE message_id = $1 RETURNING draft_id, draft_revision
		), cleared AS (
			DELETE FROM drafts d USING matched o WHERE d.id = o.draft_id AND d.revision = o.draft_revision
		)
		SELECT count(*) FROM matched`, messageID, message.ProviderID); err != nil {
			return "", fmt.Errorf("reconcile outgoing delivery: %w", err)
		}
	}
	attachmentIDs := make([]string, 0, len(message.Attachments))
	for _, attachment := range message.Attachments {
		attachmentIDs = append(attachmentIDs, attachment.ProviderID)
	}
	if _, err := transaction.Exec(ctx, "DELETE FROM attachments WHERE message_id = $1 AND NOT (provider_attachment_id = ANY($2::text[]))", messageID, attachmentIDs); err != nil {
		return "", fmt.Errorf("clear mail provider attachments: %w", err)
	}
	for _, attachment := range message.Attachments {
		if _, err := transaction.Exec(ctx, `INSERT INTO attachments (
			message_id, provider_attachment_id, file_name, content_type, byte_size, content_id, is_inline
		) VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), $7)
		ON CONFLICT (message_id, provider_attachment_id) DO UPDATE SET file_name = EXCLUDED.file_name,
		content_type = EXCLUDED.content_type, byte_size = EXCLUDED.byte_size, content_id = EXCLUDED.content_id,
		is_inline = EXCLUDED.is_inline`, messageID, attachment.ProviderID, attachment.Name,
			attachment.Type, attachment.Size, attachment.ContentID, attachment.Inline); err != nil {
			return "", fmt.Errorf("save mail provider attachment: %w", err)
		}
	}
	if err := refreshConversationState(ctx, transaction, userID, conversationID); err != nil {
		return "", err
	}
	if err := transaction.Commit(ctx); err != nil {
		return "", fmt.Errorf("commit mail provider message: %w", err)
	}
	return conversationID, nil
}

func displayAuthor(message ParsedMessage) string {
	if message.SenderName != "" {
		return message.SenderName
	}
	return message.SenderAddress
}

func resolveSyncConversation(ctx context.Context, transaction pgx.Tx, userID, accountID, accountAddress string, message ParsedMessage) (string, error) {
	var existing string
	err := transaction.QueryRow(ctx, `SELECT t.conversation_id::text FROM threads t JOIN conversations c ON c.id = t.conversation_id
		WHERE c.user_id = $1 AND t.mail_account_id = $2 AND t.provider_thread_id = $3`, userID, accountID, message.ProviderThreadID).Scan(&existing)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("find mail provider thread: %w", err)
	}
	participants := externalParticipants(accountAddress, message)
	addresses := make([]string, 0, len(participants))
	for address := range participants {
		addresses = append(addresses, address)
	}
	sort.Strings(addresses)
	if len(addresses) == 0 {
		addresses = []string{strings.ToLower(accountAddress)}
		participants[addresses[0]] = "Me"
	}
	participantKey := strings.Join(addresses, "\x1f")
	names := make([]string, 0, len(addresses))
	for _, address := range addresses {
		name := participants[address]
		if name == "" {
			name = address
		}
		names = append(names, name)
	}
	kind := "person"
	if len(addresses) > 1 {
		kind = "group"
	} else if message.Automated {
		kind = "service"
	}
	var conversationID string
	err = transaction.QueryRow(ctx, `INSERT INTO conversations (
		user_id, kind, display_name, primary_mail_account_id, display_address, initials, color, participant_key
	) VALUES ($1, $2, $3, $4, $5, $6, '#5f6f78', $7)
	ON CONFLICT (user_id, participant_key) WHERE participant_key <> '' DO UPDATE SET participant_key = EXCLUDED.participant_key
	RETURNING id::text`, userID, kind, strings.Join(names, ", "), accountID, strings.Join(addresses, ", "),
		initials(strings.Join(names, ", ")), participantKey).Scan(&conversationID)
	if err != nil {
		return "", fmt.Errorf("save synchronized conversation: %w", err)
	}
	for _, address := range addresses {
		if err := ensureConversationParticipant(ctx, transaction, userID, conversationID, address, participants[address]); err != nil {
			return "", err
		}
	}
	return conversationID, nil
}

func externalParticipants(accountAddress string, message ParsedMessage) map[string]string {
	accountAddress = strings.ToLower(accountAddress)
	result := make(map[string]string)
	add := func(address, name string) {
		address = strings.ToLower(strings.TrimSpace(address))
		if address != "" && address != accountAddress {
			result[address] = strings.TrimSpace(name)
		}
	}
	add(message.SenderAddress, message.SenderName)
	for _, address := range append(append(append([]string(nil), message.Recipients...), message.CC...), message.BCC...) {
		add(address, "")
	}
	return result
}

func ensureConversationParticipant(ctx context.Context, transaction pgx.Tx, userID, conversationID, address, name string) error {
	var identityID string
	err := transaction.QueryRow(ctx, `SELECT i.id::text FROM contact_identities i JOIN contacts c ON c.id = i.contact_id
		WHERE c.user_id = $1 AND lower(i.address) = lower($2) ORDER BY i.id LIMIT 1`, userID, address).Scan(&identityID)
	if errors.Is(err, pgx.ErrNoRows) {
		if name == "" {
			name = address
		}
		var contactID string
		if err := transaction.QueryRow(ctx, `INSERT INTO contacts (user_id, display_name) VALUES ($1, $2) RETURNING id::text`,
			userID, name).Scan(&contactID); err != nil {
			return fmt.Errorf("save synchronized contact: %w", err)
		}
		if err := transaction.QueryRow(ctx, `INSERT INTO contact_identities (contact_id, address)
			VALUES ($1, $2) RETURNING id::text`, contactID, address).Scan(&identityID); err != nil {
			return fmt.Errorf("save synchronized identity: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("find synchronized identity: %w", err)
	}
	if _, err := transaction.Exec(ctx, `INSERT INTO conversation_participants (conversation_id, contact_identity_id)
		VALUES ($1, $2) ON CONFLICT DO NOTHING`, conversationID, identityID); err != nil {
		return fmt.Errorf("save conversation participant: %w", err)
	}
	return nil
}

func refreshConversationState(ctx context.Context, transaction pgx.Tx, userID, conversationID string) error {
	if _, err := transaction.Exec(ctx, `UPDATE conversations c SET
		preview = COALESCE((SELECT left(m.text_body, 500) FROM messages m JOIN threads t ON t.id = m.thread_id
			WHERE t.conversation_id = c.id AND m.deleted_at IS NULL AND NOT ('TRASH' = ANY(m.provider_labels))
			ORDER BY m.sent_at DESC, m.id DESC LIMIT 1), ''),
		updated_at = COALESCE((SELECT max(m.sent_at) FROM messages m JOIN threads t ON t.id = m.thread_id
			WHERE t.conversation_id = c.id AND m.deleted_at IS NULL AND NOT ('TRASH' = ANY(m.provider_labels))), c.updated_at),
		spam = EXISTS (SELECT 1 FROM messages m JOIN threads t ON t.id = m.thread_id
			WHERE t.conversation_id = c.id AND m.deleted_at IS NULL AND NOT ('TRASH' = ANY(m.provider_labels))
			AND 'SPAM' = ANY(m.provider_labels))
			AND NOT EXISTS (SELECT 1 FROM messages m JOIN threads t ON t.id = m.thread_id
			WHERE t.conversation_id = c.id AND m.deleted_at IS NULL AND NOT ('TRASH' = ANY(m.provider_labels))
			AND NOT ('SPAM' = ANY(m.provider_labels))),
		archived = NOT EXISTS (SELECT 1 FROM messages m JOIN threads t ON t.id = m.thread_id
			WHERE t.conversation_id = c.id AND m.deleted_at IS NULL AND NOT ('TRASH' = ANY(m.provider_labels))
			AND 'INBOX' = ANY(m.provider_labels))
		WHERE c.user_id = $1 AND c.id = $2`, userID, conversationID); err != nil {
		return fmt.Errorf("refresh synchronized conversation: %w", err)
	}
	if _, err := transaction.Exec(ctx, `DELETE FROM folder_conversations WHERE conversation_id = $1 AND source = 'automatic'`, conversationID); err != nil {
		return fmt.Errorf("clear automatic folders: %w", err)
	}
	return nil
}

func (syncer *MailSyncer) deleteMessage(ctx context.Context, userID, accountID, providerMessageID string) error {
	transaction, err := syncer.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("start mail provider deletion: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	var conversationID string
	err = transaction.QueryRow(ctx, `UPDATE messages m SET deleted_at = now() FROM threads t, conversations c
		WHERE m.thread_id = t.id AND t.conversation_id = c.id AND c.user_id = $1 AND m.mail_account_id = $2
		AND m.provider_message_id = $3 RETURNING c.id::text`, userID, accountID, providerMessageID).Scan(&conversationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete synchronized message: %w", err)
	}
	if err := refreshConversationState(ctx, transaction, userID, conversationID); err != nil {
		return err
	}
	if err := transaction.Commit(ctx); err != nil {
		return fmt.Errorf("commit mail provider deletion: %w", err)
	}
	syncer.store.publish(userID, Event{Type: "message.deleted", ID: conversationID})
	return nil
}

func (syncer *MailSyncer) saveCursor(ctx context.Context, accountID, cursor string) error {
	if cursor == "" {
		return errors.New("mail provider returned an empty history cursor")
	}
	_, err := syncer.pool.Exec(ctx, `INSERT INTO provider_sync_states (mail_account_id, cursor, last_success_at, last_error_code)
		VALUES ($1, $2, now(), NULL) ON CONFLICT (mail_account_id) DO UPDATE SET cursor = EXCLUDED.cursor,
		last_success_at = EXCLUDED.last_success_at, last_error_code = NULL, updated_at = now()`, accountID, cursor)
	if err != nil {
		return fmt.Errorf("save mail provider cursor: %w", err)
	}
	return nil
}

func syncErrorCode(err error) string {
	switch {
	case errors.Is(err, errProviderAuthorization):
		return "authorization"
	case errors.Is(err, errProviderCursor):
		return "cursor"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	default:
		return "temporary"
	}
}
