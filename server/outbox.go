package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	outboxIdleInterval = time.Minute
	outboxUnknownAfter = 2 * time.Minute
)

type outboxJob struct {
	ID               string
	UserID           string
	AccountID        string
	ConversationID   string
	ThreadID         string
	MessageID        string
	ProviderThreadID string
	FromName         string
	FromAddress      string
	Recipients       []Recipient
	CC               []Recipient
	BCC              []Recipient
	Subject          string
	Body             string
	HTML             string
	ReplyMessageID   string
	References       []string
	CreatedAt        time.Time
}

type OutboxWorker struct {
	pool     *pgxpool.Pool
	provider MailProvider
	store    *PostgresStore
	logger   *slog.Logger
	wake     chan struct{}
}

func NewOutboxWorker(pool *pgxpool.Pool, provider MailProvider, store *PostgresStore, logger *slog.Logger) *OutboxWorker {
	if logger == nil {
		logger = slog.Default()
	}
	return &OutboxWorker{pool: pool, provider: provider, store: store, logger: logger, wake: make(chan struct{}, 1)}
}

func (worker *OutboxWorker) Trigger() {
	select {
	case worker.wake <- struct{}{}:
	default:
	}
}

func (worker *OutboxWorker) Run(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-worker.wake:
			stopTimer(timer)
		case <-timer.C:
		}
		worker.failUnknownDeliveries(ctx)
		for {
			processed, err := worker.SendNext(ctx)
			if err != nil && !errors.Is(err, context.Canceled) {
				worker.logger.Warn("Outgoing message delivery failed", "error", err)
			}
			if !processed || ctx.Err() != nil {
				break
			}
		}
		timer.Reset(worker.nextDelay(ctx))
	}
}

func stopTimer(timer *time.Timer) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
}

func (worker *OutboxWorker) nextDelay(ctx context.Context) time.Duration {
	var seconds float64
	err := worker.pool.QueryRow(ctx, `SELECT COALESCE(GREATEST(
		EXTRACT(EPOCH FROM (min(send_at) - clock_timestamp())), 0), 60)
		FROM outbox WHERE state = 'waiting' AND message_id IS NOT NULL`).Scan(&seconds)
	if err != nil {
		return outboxIdleInterval
	}
	delay := time.Duration(seconds * float64(time.Second))
	if delay < 50*time.Millisecond {
		return 50 * time.Millisecond
	}
	if delay > outboxIdleInterval {
		return outboxIdleInterval
	}
	return delay
}

func (worker *OutboxWorker) SendNext(ctx context.Context) (bool, error) {
	job, found, err := worker.claim(ctx)
	if err != nil || !found {
		return found, err
	}
	raw, messageIDHeader, err := buildRFCMessage(job)
	if err != nil {
		if failErr := worker.fail(ctx, job, "invalid_message"); failErr != nil {
			return true, errors.Join(err, failErr)
		}
		return true, err
	}
	if _, err := worker.pool.Exec(ctx, `UPDATE messages SET message_id_header = $2
		WHERE id = $1 AND delivery_state = 'waiting'`, job.MessageID, messageIDHeader); err != nil {
		if failErr := worker.fail(ctx, job, "local_storage"); failErr != nil {
			return true, errors.Join(err, failErr)
		}
		return true, fmt.Errorf("store outgoing message identifier: %w", err)
	}
	sent, err := worker.provider.SendMessage(ctx, job.AccountID, job.ProviderThreadID, raw)
	if err != nil {
		if failErr := worker.fail(ctx, job, deliveryErrorCode(err)); failErr != nil {
			return true, errors.Join(err, failErr)
		}
		return true, err
	}
	if err := worker.complete(ctx, job, sent, messageIDHeader); err != nil {
		return true, err
	}
	worker.store.publish(job.UserID, Event{Type: "outbox.sent", ID: job.ConversationID})
	return true, nil
}

func (worker *OutboxWorker) claim(ctx context.Context) (outboxJob, bool, error) {
	var job outboxJob
	var recipients, cc, bcc []byte
	err := worker.pool.QueryRow(ctx, `WITH candidate AS (
		SELECT id FROM outbox WHERE state = 'waiting' AND send_at <= now() AND message_id IS NOT NULL
		ORDER BY send_at, id FOR UPDATE SKIP LOCKED LIMIT 1
	), claimed AS (
		UPDATE outbox o SET state = 'sending', attempt_count = attempt_count + 1, updated_at = now()
		FROM candidate c WHERE o.id = c.id RETURNING o.*
	)
	SELECT o.id::text, o.user_id::text, o.mail_account_id::text, o.conversation_id::text,
		o.thread_id::text, o.message_id::text, COALESCE(t.provider_thread_id, ''),
		COALESCE(NULLIF(a.display_name, ''), a.address), a.address, o.recipients, o.cc_recipients, o.bcc_recipients, o.subject, o.text_body, o.html_body,
		COALESCE(reply.message_id_header, ''), COALESCE(reply.reference_headers, '{}'::text[]), o.created_at
	FROM claimed o
	JOIN mail_accounts a ON a.id = o.mail_account_id
	JOIN threads t ON t.id = o.thread_id
	JOIN messages m ON m.id = o.message_id
	LEFT JOIN messages reply ON reply.id = o.reply_to_message_id`).Scan(
		&job.ID, &job.UserID, &job.AccountID, &job.ConversationID, &job.ThreadID, &job.MessageID,
		&job.ProviderThreadID, &job.FromName, &job.FromAddress, &recipients, &cc, &bcc, &job.Subject, &job.Body, &job.HTML,
		&job.ReplyMessageID, &job.References, &job.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return outboxJob{}, false, nil
	}
	if err != nil {
		return outboxJob{}, false, fmt.Errorf("claim outgoing message: %w", err)
	}
	if err := json.Unmarshal(recipients, &job.Recipients); err != nil {
		_ = worker.fail(ctx, job, "invalid_recipients")
		return outboxJob{}, true, fmt.Errorf("decode outgoing recipients: %w", err)
	}
	if err := json.Unmarshal(cc, &job.CC); err != nil {
		_ = worker.fail(ctx, job, "invalid_recipients")
		return outboxJob{}, true, fmt.Errorf("decode outgoing CC recipients: %w", err)
	}
	if err := json.Unmarshal(bcc, &job.BCC); err != nil {
		_ = worker.fail(ctx, job, "invalid_recipients")
		return outboxJob{}, true, fmt.Errorf("decode outgoing BCC recipients: %w", err)
	}
	return job, true, nil
}

func buildRFCMessage(job outboxJob) ([]byte, string, error) {
	if !validHeaderValue(job.Subject) || !validMailbox(job.FromAddress) || !validDisplayName(job.FromName) || !validEnvelope(job.Recipients, job.CC, job.BCC) {
		return nil, "", errInvalid
	}
	messageID := "<" + job.ID + "@kern.email>"
	from := (&mail.Address{Name: job.FromName, Address: job.FromAddress}).String()
	var message bytes.Buffer
	writeMailHeader(&message, "Date", job.CreatedAt.Format(time.RFC1123Z))
	writeMailHeader(&message, "Message-ID", messageID)
	writeMailHeader(&message, "From", from)
	writeMailHeader(&message, "To", formatRecipients(job.Recipients))
	if len(job.CC) > 0 {
		writeMailHeader(&message, "Cc", formatRecipients(job.CC))
	}
	if len(job.BCC) > 0 {
		writeMailHeader(&message, "Bcc", formatRecipients(job.BCC))
	}
	writeMailHeader(&message, "Subject", mime.QEncoding.Encode("utf-8", job.Subject))
	if validMessageID(job.ReplyMessageID) {
		writeMailHeader(&message, "In-Reply-To", job.ReplyMessageID)
		references := validReferences(append(append([]string(nil), job.References...), job.ReplyMessageID))
		if len(references) > 0 {
			writeMailHeader(&message, "References", strings.Join(references, " "))
		}
	}
	writeMailHeader(&message, "MIME-Version", "1.0")
	if job.HTML != "" {
		writer := multipart.NewWriter(&message)
		if err := writer.SetBoundary("kern-" + strings.ReplaceAll(job.ID, "-", "")); err != nil {
			return nil, "", fmt.Errorf("set outgoing MIME boundary: %w", err)
		}
		writeMailHeader(&message, "Content-Type", `multipart/alternative; boundary="`+writer.Boundary()+`"`)
		message.WriteString("\r\n")
		if err := writeMIMEPart(writer, `text/plain; charset="UTF-8"`, job.Body); err != nil {
			return nil, "", err
		}
		if err := writeMIMEPart(writer, `text/html; charset="UTF-8"`, job.HTML); err != nil {
			return nil, "", err
		}
		if err := writer.Close(); err != nil {
			return nil, "", fmt.Errorf("finish outgoing MIME message: %w", err)
		}
		return message.Bytes(), messageID, nil
	}
	writeMailHeader(&message, "Content-Type", `text/plain; charset="UTF-8"`)
	writeMailHeader(&message, "Content-Transfer-Encoding", "quoted-printable")
	message.WriteString("\r\n")
	if err := writeQuotedPrintable(&message, job.Body); err != nil {
		return nil, "", err
	}
	return message.Bytes(), messageID, nil
}

func writeMIMEPart(writer *multipart.Writer, contentType, body string) error {
	header := make(textproto.MIMEHeader)
	header.Set("Content-Type", contentType)
	header.Set("Content-Transfer-Encoding", "quoted-printable")
	part, err := writer.CreatePart(header)
	if err != nil {
		return fmt.Errorf("create outgoing MIME part: %w", err)
	}
	return writeQuotedPrintable(part, body)
}

func writeQuotedPrintable(output io.Writer, body string) error {
	body = strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n")
	body = strings.ReplaceAll(body, "\n", "\r\n")
	encoded := quotedprintable.NewWriter(output)
	if _, err := encoded.Write([]byte(body)); err != nil {
		return fmt.Errorf("encode outgoing body: %w", err)
	}
	if err := encoded.Close(); err != nil {
		return fmt.Errorf("finish outgoing body: %w", err)
	}
	return nil
}

func formatRecipients(recipients []Recipient) string {
	formatted := make([]string, 0, len(recipients))
	for _, recipient := range recipients {
		formatted = append(formatted, (&mail.Address{Name: strings.TrimSpace(recipient.Name),
			Address: strings.ToLower(strings.TrimSpace(recipient.Address))}).String())
	}
	return strings.Join(formatted, ", ")
}

func writeMailHeader(message *bytes.Buffer, name, value string) {
	_, _ = fmt.Fprintf(message, "%s: %s\r\n", name, value)
}

func validMailbox(value string) bool {
	parsed, err := mail.ParseAddress(strings.TrimSpace(value))
	return err == nil && strings.EqualFold(parsed.Address, strings.TrimSpace(value))
}

func validDisplayName(value string) bool {
	return len(value) <= 320 && !strings.ContainsAny(value, "\r\n")
}

func validMessageID(value string) bool {
	value = strings.TrimSpace(value)
	return len(value) >= 3 && len(value) <= 998 && value[0] == '<' && value[len(value)-1] == '>' && !strings.ContainsAny(value, " \t\r\n")
}

func validReferences(values []string) []string {
	result := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		if validMessageID(value) && !seen[value] {
			seen[value] = true
			result = append(result, value)
		}
	}
	for len(strings.Join(result, " ")) > 900 {
		result = result[1:]
	}
	return result
}

func (worker *OutboxWorker) complete(ctx context.Context, job outboxJob, sent ProviderSentMessage, messageIDHeader string) error {
	if sent.ID == "" || sent.ThreadID == "" {
		invalid := errors.New("provider returned an invalid outgoing message")
		if err := worker.fail(ctx, job, "invalid_provider_response"); err != nil {
			return errors.Join(invalid, err)
		}
		return invalid
	}
	transaction, err := worker.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("start outgoing completion: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	var existingThreadID string
	err = transaction.QueryRow(ctx, `SELECT id::text FROM threads WHERE mail_account_id = $1
		AND provider_thread_id = $2 AND id::text <> $3`, job.AccountID, sent.ThreadID, job.ThreadID).Scan(&existingThreadID)
	if err == nil {
		if _, err := transaction.Exec(ctx, `UPDATE messages SET thread_id = $2 WHERE id = $1`, job.MessageID, existingThreadID); err != nil {
			return fmt.Errorf("merge outgoing thread: %w", err)
		}
		if _, err := transaction.Exec(ctx, `UPDATE outbox SET thread_id = $2 WHERE id = $1`, job.ID, existingThreadID); err != nil {
			return fmt.Errorf("merge outgoing queue thread: %w", err)
		}
		if _, err := transaction.Exec(ctx, `DELETE FROM threads WHERE id = $1 AND NOT EXISTS (
			SELECT 1 FROM messages WHERE thread_id = $1)`, job.ThreadID); err != nil {
			return fmt.Errorf("remove merged outgoing thread: %w", err)
		}
	} else if errors.Is(err, pgx.ErrNoRows) {
		if _, err := transaction.Exec(ctx, `UPDATE threads SET provider_thread_id = $2 WHERE id = $1`, job.ThreadID, sent.ThreadID); err != nil {
			return fmt.Errorf("save outgoing provider thread: %w", err)
		}
	} else {
		return fmt.Errorf("find outgoing provider thread: %w", err)
	}
	command, err := transaction.Exec(ctx, `UPDATE outbox SET state = 'sent', provider_message_id = $2,
		last_error_code = NULL, updated_at = now() WHERE id = $1 AND state = 'sending'`, job.ID, sent.ID)
	if err != nil {
		return fmt.Errorf("complete outgoing queue item: %w", err)
	}
	if command.RowsAffected() != 1 {
		return errors.New("outgoing queue item changed during delivery")
	}
	if _, err := transaction.Exec(ctx, `UPDATE messages SET provider_message_id = $2, message_id_header = $3,
		delivery_state = 'sent', provider_labels = $4 WHERE id = $1`, job.MessageID, sent.ID, messageIDHeader, sent.LabelIDs); err != nil {
		return fmt.Errorf("complete outgoing message: %w", err)
	}
	if _, err := transaction.Exec(ctx, `DELETE FROM drafts WHERE user_id = $1 AND conversation_id = $2`, job.UserID, job.ConversationID); err != nil {
		return fmt.Errorf("clear sent draft: %w", err)
	}
	if err := transaction.Commit(ctx); err != nil {
		return fmt.Errorf("commit outgoing completion: %w", err)
	}
	return nil
}

func (worker *OutboxWorker) fail(ctx context.Context, job outboxJob, code string) error {
	transaction, err := worker.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("start outgoing failure: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	if _, err := transaction.Exec(ctx, `UPDATE outbox SET state = 'failed', last_error_code = $2, updated_at = now()
		WHERE id = $1 AND state = 'sending'`, job.ID, code); err != nil {
		return fmt.Errorf("fail outgoing queue item: %w", err)
	}
	if _, err := transaction.Exec(ctx, `UPDATE messages SET delivery_state = 'failed' WHERE id = $1`, job.MessageID); err != nil {
		return fmt.Errorf("fail outgoing message: %w", err)
	}
	if err := transaction.Commit(ctx); err != nil {
		return fmt.Errorf("commit outgoing failure: %w", err)
	}
	worker.store.publish(job.UserID, Event{Type: "outbox.failed", ID: job.ConversationID})
	return nil
}

func (worker *OutboxWorker) failUnknownDeliveries(ctx context.Context) {
	rows, err := worker.pool.Query(ctx, `WITH failed AS (
		UPDATE outbox SET state = 'failed', last_error_code = 'delivery_unknown', updated_at = now()
		WHERE state = 'sending' AND updated_at < now() - ($1 * interval '1 second')
		RETURNING user_id, conversation_id, message_id
	), messages AS (
		UPDATE messages m SET delivery_state = 'failed' FROM failed f WHERE m.id = f.message_id
	)
	SELECT user_id::text, conversation_id::text FROM failed`, int(outboxUnknownAfter.Seconds()))
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			worker.logger.Warn("Unknown outgoing deliveries could not be closed", "error", err)
		}
		return
	}
	defer rows.Close()
	for rows.Next() {
		var userID, conversationID string
		if err := rows.Scan(&userID, &conversationID); err != nil {
			worker.logger.Warn("Unknown outgoing delivery could not be read", "error", err)
			return
		}
		worker.store.publish(userID, Event{Type: "outbox.failed", ID: conversationID})
	}
}

func deliveryErrorCode(err error) string {
	switch {
	case errors.Is(err, errProviderAuthorization):
		return "authorization"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "provider"
	}
}
