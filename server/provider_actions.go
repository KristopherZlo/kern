package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type ProviderActions struct {
	pool      *pgxpool.Pool
	providers map[string]MailProvider
	store     *PostgresStore
	logger    *slog.Logger
	wake      chan struct{}
}

func NewProviderActions(pool *pgxpool.Pool, provider MailProvider, store *PostgresStore, logger *slog.Logger) *ProviderActions {
	return NewMultiProviderActions(pool, map[string]MailProvider{"google": provider}, store, logger)
}

func NewMultiProviderActions(pool *pgxpool.Pool, providers map[string]MailProvider, store *PostgresStore, logger *slog.Logger) *ProviderActions {
	if logger == nil {
		logger = slog.Default()
	}
	return &ProviderActions{pool: pool, providers: providers, store: store, logger: logger, wake: make(chan struct{}, 1)}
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
	provider := actions.providers[providerName]
	if provider == nil || providerMessageID == "" {
		return nil, errInvalid
	}
	return provider.GetOriginal(ctx, accountID, providerMessageID)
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
	provider := actions.providers[providerName]
	if provider == nil || providerMessageID == "" || providerAttachmentID == "" {
		return AttachmentDownload{}, errInvalid
	}
	result.Data, err = provider.GetAttachment(ctx, accountID, providerMessageID, providerAttachmentID)
	if err != nil {
		return AttachmentDownload{}, err
	}
	if int64(len(result.Data)) != expectedSize {
		return AttachmentDownload{}, fmt.Errorf("provider attachment size does not match metadata")
	}
	return result, nil
}

func (actions *ProviderActions) SetReadState(ctx context.Context, userID, messageID, state string) (Message, error) {
	if err := actions.SetReadStates(ctx, userID, []string{messageID}, state); err != nil {
		return Message{}, err
	}
	if actions.store == nil {
		return Message{}, errNotConfigured
	}
	return actions.store.message(ctx, userID, messageID)
}

func (actions *ProviderActions) SetReadStates(ctx context.Context, userID string, messageIDs []string, state string) error {
	if state != "read" && state != "unread" && state != "keep" {
		return errInvalid
	}
	if len(messageIDs) == 0 || len(messageIDs) > 1000 {
		return errInvalid
	}
	transaction, err := actions.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("start read state update: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	rows, err := transaction.Query(ctx, `SELECT m.id::text, m.mail_account_id::text, COALESCE(m.provider_message_id, ''), a.provider
		FROM messages m JOIN threads t ON t.id = m.thread_id JOIN conversations c ON c.id = t.conversation_id
		JOIN mail_accounts a ON a.id = m.mail_account_id
		WHERE c.user_id = $1 AND m.id::text = ANY($2::text[]) AND m.sender_kind = 'them' AND m.deleted_at IS NULL
		ORDER BY m.mail_account_id, m.id`, userID, messageIDs)
	if err != nil {
		return fmt.Errorf("load provider messages: %w", err)
	}
	jobMessageIDs := make([]string, 0, len(messageIDs))
	jobAccountIDs := make([]string, 0, len(messageIDs))
	providerMessageIDs := make([]string, 0, len(messageIDs))
	found := 0
	for rows.Next() {
		var messageID, accountID, providerMessageID, providerName string
		if err := rows.Scan(&messageID, &accountID, &providerMessageID, &providerName); err != nil {
			rows.Close()
			return fmt.Errorf("scan provider messages: %w", err)
		}
		found++
		if providerMessageID != "" && actions.providers[providerName] != nil {
			jobMessageIDs = append(jobMessageIDs, messageID)
			jobAccountIDs = append(jobAccountIDs, accountID)
			providerMessageIDs = append(providerMessageIDs, providerMessageID)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("load provider messages: %w", err)
	}
	rows.Close()
	if found != len(messageIDs) {
		return errNotFound
	}
	command, err := transaction.Exec(ctx, `UPDATE messages SET read_state = $3
		WHERE id::text = ANY($2::text[]) AND EXISTS (
			SELECT 1 FROM threads t JOIN conversations c ON c.id = t.conversation_id
			WHERE t.id = messages.thread_id AND c.user_id = $1
		)`, userID, messageIDs, state)
	if err != nil {
		return fmt.Errorf("store read states: %w", err)
	}
	if command.RowsAffected() != int64(len(messageIDs)) {
		return errNotFound
	}
	if len(jobMessageIDs) > 0 {
		if _, err := transaction.Exec(ctx, `INSERT INTO read_state_jobs (
			user_id, mail_account_id, message_id, provider_message_id, desired_state
		) SELECT $1::uuid, item.account_id::uuid, item.message_id::uuid, item.provider_message_id, $5
			FROM unnest($2::text[], $3::text[], $4::text[]) AS item(message_id, account_id, provider_message_id)
			ON CONFLICT (message_id) DO UPDATE SET
				mail_account_id = EXCLUDED.mail_account_id, provider_message_id = EXCLUDED.provider_message_id,
				desired_state = EXCLUDED.desired_state, generation = gen_random_uuid(), state = 'waiting',
				attempt_count = 0, next_attempt_at = now(), last_error = NULL, updated_at = now()`,
			userID, jobMessageIDs, jobAccountIDs, providerMessageIDs, state); err != nil {
			return fmt.Errorf("queue provider read states: %w", err)
		}
	}
	if err := transaction.Commit(ctx); err != nil {
		return fmt.Errorf("commit read states: %w", err)
	}
	if actions.store != nil {
		actions.store.publish(userID, Event{Type: "messages.read_state_changed"})
	}
	actions.Trigger()
	return nil
}

type readStateJob struct {
	ID                string
	Generation        string
	UserID            string
	AccountID         string
	ProviderMessageID string
	State             string
	Provider          string
}

func (actions *ProviderActions) Trigger() {
	select {
	case actions.wake <- struct{}{}:
	default:
	}
}

func (actions *ProviderActions) Run(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-actions.wake:
			stopTimer(timer)
		case <-timer.C:
		}
		actions.recoverReadStateJobs(ctx)
		for {
			processed, err := actions.ProcessReadStateJobs(ctx)
			if err != nil && !errors.Is(err, context.Canceled) {
				actions.logger.Warn("Provider read state update failed", "error", err)
			}
			if !processed || ctx.Err() != nil {
				break
			}
		}
		timer.Reset(actions.nextReadStateDelay(ctx))
	}
}

func (actions *ProviderActions) ProcessReadStateJobs(ctx context.Context) (bool, error) {
	jobs, err := actions.claimReadStateJobs(ctx)
	if err != nil || len(jobs) == 0 {
		return false, err
	}
	providerIDs := make([]string, 0, len(jobs))
	for _, job := range jobs {
		providerIDs = append(providerIDs, job.ProviderMessageID)
	}
	addLabels, removeLabels := []string{"UNREAD"}, []string(nil)
	if jobs[0].State == "read" {
		addLabels, removeLabels = nil, []string{"UNREAD"}
	}
	provider := actions.providers[jobs[0].Provider]
	if provider == nil {
		return true, actions.retryReadStateJobs(ctx, jobs, errNotConfigured)
	}
	if err := provider.ModifyMessages(ctx, jobs[0].AccountID, providerIDs, addLabels, removeLabels); err != nil {
		if retryErr := actions.retryReadStateJobs(ctx, jobs, err); retryErr != nil {
			return true, errors.Join(err, retryErr)
		}
		return true, err
	}
	if err := actions.completeReadStateJobs(ctx, jobs); err != nil {
		return true, err
	}
	return true, nil
}

func (actions *ProviderActions) claimReadStateJobs(ctx context.Context) ([]readStateJob, error) {
	transaction, err := actions.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("start provider action claim: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	rows, err := transaction.Query(ctx, `WITH target AS (
		SELECT mail_account_id, desired_state FROM read_state_jobs
		WHERE state = 'waiting' AND next_attempt_at <= now()
		ORDER BY next_attempt_at, created_at LIMIT 1 FOR UPDATE SKIP LOCKED
	), candidates AS (
		SELECT job.id FROM read_state_jobs job, target
		WHERE job.mail_account_id = target.mail_account_id AND job.desired_state = target.desired_state
		AND job.state = 'waiting' AND job.next_attempt_at <= now()
		ORDER BY job.next_attempt_at, job.created_at LIMIT 1000 FOR UPDATE OF job SKIP LOCKED
	), claimed AS (
		UPDATE read_state_jobs job SET state = 'sending', updated_at = now()
		FROM candidates WHERE job.id = candidates.id RETURNING job.*
	)
	SELECT claimed.id::text, claimed.generation::text, claimed.user_id::text, claimed.mail_account_id::text,
		claimed.provider_message_id, claimed.desired_state, account.provider
	FROM claimed JOIN mail_accounts account ON account.id = claimed.mail_account_id ORDER BY claimed.id`)
	if err != nil {
		return nil, fmt.Errorf("claim provider read states: %w", err)
	}
	jobs := make([]readStateJob, 0)
	for rows.Next() {
		var job readStateJob
		if err := rows.Scan(&job.ID, &job.Generation, &job.UserID, &job.AccountID, &job.ProviderMessageID, &job.State, &job.Provider); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan provider read state: %w", err)
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("scan provider read states: %w", err)
	}
	rows.Close()
	if err := transaction.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit provider action claim: %w", err)
	}
	return jobs, nil
}

func readStateJobKeys(jobs []readStateJob) ([]string, []string) {
	ids := make([]string, 0, len(jobs))
	generations := make([]string, 0, len(jobs))
	for _, job := range jobs {
		ids = append(ids, job.ID)
		generations = append(generations, job.Generation)
	}
	return ids, generations
}

func (actions *ProviderActions) completeReadStateJobs(ctx context.Context, jobs []readStateJob) error {
	ids, generations := readStateJobKeys(jobs)
	_, err := actions.pool.Exec(ctx, `DELETE FROM read_state_jobs job USING
		unnest($1::text[], $2::text[]) AS completed(id, generation)
		WHERE job.id::text = completed.id AND job.generation::text = completed.generation`, ids, generations)
	if err != nil {
		return fmt.Errorf("complete provider read states: %w", err)
	}
	return nil
}

func (actions *ProviderActions) retryReadStateJobs(ctx context.Context, jobs []readStateJob, providerErr error) error {
	ids, generations := readStateJobKeys(jobs)
	retryAfter := max(int(providerRetryAfter(providerErr).Seconds()), 0)
	_, err := actions.pool.Exec(ctx, `UPDATE read_state_jobs job SET state = 'waiting', attempt_count = attempt_count + 1,
		next_attempt_at = now() + make_interval(secs => GREATEST($4, LEAST(3600, power(2, LEAST(attempt_count + 1, 11))::int))),
		last_error = $3, updated_at = now() FROM unnest($1::text[], $2::text[]) AS failed(id, generation)
		WHERE job.id::text = failed.id AND job.generation::text = failed.generation`, ids, generations, deliveryErrorCode(providerErr), retryAfter)
	if err != nil {
		return fmt.Errorf("retry provider read states: %w", err)
	}
	return nil
}

func (actions *ProviderActions) recoverReadStateJobs(ctx context.Context) {
	if _, err := actions.pool.Exec(ctx, `UPDATE read_state_jobs SET state = 'waiting', attempt_count = attempt_count + 1,
		next_attempt_at = now(), last_error = 'worker_interrupted', updated_at = now()
		WHERE state = 'sending' AND updated_at < now() - interval '2 minutes'`); err != nil && !errors.Is(err, context.Canceled) {
		actions.logger.Warn("Interrupted provider read states could not be recovered", "error", err)
	}
}

func (actions *ProviderActions) nextReadStateDelay(ctx context.Context) time.Duration {
	var seconds float64
	if err := actions.pool.QueryRow(ctx, `SELECT COALESCE(GREATEST(
		EXTRACT(EPOCH FROM (min(next_attempt_at) - clock_timestamp())), 0), 60)
		FROM read_state_jobs WHERE state = 'waiting'`).Scan(&seconds); err != nil {
		return time.Minute
	}
	delay := time.Duration(seconds * float64(time.Second))
	if delay < 50*time.Millisecond {
		return 50 * time.Millisecond
	}
	if delay > time.Minute {
		return time.Minute
	}
	return delay
}

func (actions *ProviderActions) PatchConversation(ctx context.Context, userID, conversationID string, patch ConversationPatch) error {
	if patch.Archived == nil && patch.Spam == nil {
		return nil
	}
	rows, err := actions.pool.Query(ctx, `SELECT m.mail_account_id::text, m.provider_message_id, a.provider
		FROM messages m JOIN threads t ON t.id = m.thread_id JOIN conversations c ON c.id = t.conversation_id
		JOIN mail_accounts a ON a.id = m.mail_account_id
		WHERE c.user_id = $1 AND c.id::text = $2 AND m.provider_message_id IS NOT NULL
		AND m.deleted_at IS NULL ORDER BY a.provider, m.mail_account_id, m.id`, userID, conversationID)
	if err != nil {
		return fmt.Errorf("load provider conversation: %w", err)
	}
	defer rows.Close()
	type providerAccount struct{ provider, account string }
	messagesByAccount := make(map[providerAccount][]string)
	for rows.Next() {
		var accountID, providerMessageID, providerName string
		if err := rows.Scan(&accountID, &providerMessageID, &providerName); err != nil {
			return fmt.Errorf("scan provider conversation: %w", err)
		}
		if actions.providers[providerName] != nil {
			key := providerAccount{provider: providerName, account: accountID}
			messagesByAccount[key] = append(messagesByAccount[key], providerMessageID)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load provider conversation: %w", err)
	}
	addLabels, removeLabels := conversationLabelChanges(patch)
	for key, messageIDs := range messagesByAccount {
		for start := 0; start < len(messageIDs); start += 1000 {
			end := min(start+1000, len(messageIDs))
			if err := actions.providers[key.provider].ModifyMessages(ctx, key.account, messageIDs[start:end], addLabels, removeLabels); err != nil {
				return err
			}
		}
	}
	return nil
}

func (actions *ProviderActions) TrashConversations(ctx context.Context, userID string, conversationIDs []string) error {
	if len(conversationIDs) == 0 || len(conversationIDs) > 100 {
		return errInvalid
	}
	var owned int
	if err := actions.pool.QueryRow(ctx, `SELECT count(*) FROM conversations
		WHERE user_id = $1 AND id::text = ANY($2::text[])`, userID, conversationIDs).Scan(&owned); err != nil {
		return fmt.Errorf("check provider conversations for trash: %w", err)
	}
	if owned != len(conversationIDs) {
		return errNotFound
	}
	var sending bool
	if err := actions.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM outbox
		WHERE user_id = $1 AND conversation_id::text = ANY($2::text[]) AND state IN ('waiting', 'sending'))`, userID, conversationIDs).Scan(&sending); err != nil {
		return fmt.Errorf("check provider conversation delivery before trash: %w", err)
	}
	if sending {
		return errPendingDelivery
	}
	rows, err := actions.pool.Query(ctx, `SELECT m.mail_account_id::text, m.provider_message_id, a.provider
		FROM messages m JOIN threads t ON t.id = m.thread_id JOIN conversations c ON c.id = t.conversation_id
		JOIN mail_accounts a ON a.id = m.mail_account_id
		WHERE c.user_id = $1 AND c.id::text = ANY($2::text[]) AND m.provider_message_id IS NOT NULL
		AND m.deleted_at IS NULL AND NOT ('TRASH' = ANY(m.provider_labels))
		ORDER BY a.provider, m.mail_account_id, m.id`, userID, conversationIDs)
	if err != nil {
		return fmt.Errorf("load provider conversations for trash: %w", err)
	}
	defer rows.Close()
	type providerAccount struct{ provider, account string }
	messagesByAccount := make(map[providerAccount][]string)
	for rows.Next() {
		var accountID, providerMessageID, providerName string
		if err := rows.Scan(&accountID, &providerMessageID, &providerName); err != nil {
			return fmt.Errorf("scan provider conversations for trash: %w", err)
		}
		if actions.providers[providerName] != nil {
			key := providerAccount{provider: providerName, account: accountID}
			messagesByAccount[key] = append(messagesByAccount[key], providerMessageID)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load provider conversations for trash: %w", err)
	}
	for key, messageIDs := range messagesByAccount {
		for start := 0; start < len(messageIDs); start += 1000 {
			end := min(start+1000, len(messageIDs))
			if err := actions.providers[key.provider].ModifyMessages(ctx, key.account, messageIDs[start:end], []string{"TRASH"}, []string{"INBOX", "SPAM"}); err != nil {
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
