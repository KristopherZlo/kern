package main

import (
	"bytes"
	"context"
	"encoding/base64"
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
	Provider         string
	ConversationID   string
	ThreadID         string
	MessageID        string
	DraftID          string
	DraftRevision    string
	ProviderThreadID string
	FromName         string
	FromAddress      string
	Recipients       []Recipient
	CC               []Recipient
	BCC              []Recipient
	Subject          string
	Body             string
	HTML             string
	AttachmentIDs    []string
	Attachments      []outgoingAttachment
	ReplyMessageID   string
	References       []string
	CreatedAt        time.Time
}

type outgoingAttachment struct {
	Attachment
	Data []byte
}

type OutboxWorker struct {
	pool      *pgxpool.Pool
	providers map[string]MailProvider
	store     *PostgresStore
	logger    *slog.Logger
	wake      chan struct{}
}

func NewOutboxWorker(pool *pgxpool.Pool, provider MailProvider, store *PostgresStore, logger *slog.Logger) *OutboxWorker {
	return NewMultiProviderOutboxWorker(pool, map[string]MailProvider{"google": provider}, store, logger)
}

func NewMultiProviderOutboxWorker(pool *pgxpool.Pool, providers map[string]MailProvider, store *PostgresStore, logger *slog.Logger) *OutboxWorker {
	if logger == nil {
		logger = slog.Default()
	}
	return &OutboxWorker{pool: pool, providers: providers, store: store, logger: logger, wake: make(chan struct{}, 1)}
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
		worker.cleanupExpiredAttachments(ctx)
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

func (worker *OutboxWorker) cleanupExpiredAttachments(ctx context.Context) {
	if _, err := worker.pool.Exec(ctx, `DELETE FROM attachment_uploads WHERE id IN (
		SELECT u.id FROM attachment_uploads u WHERE u.expires_at <= now()
		AND NOT EXISTS (SELECT 1 FROM drafts d WHERE u.id = ANY(d.attachment_upload_ids))
		AND NOT EXISTS (SELECT 1 FROM outbox o WHERE o.state IN ('waiting', 'sending') AND u.id = ANY(o.attachment_upload_ids))
		ORDER BY u.expires_at LIMIT 100
	)`); err != nil && !errors.Is(err, context.Canceled) {
		worker.logger.Warn("Expired attachment uploads could not be removed", "error", err)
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
	job.Attachments, err = worker.loadAttachments(ctx, job)
	if err != nil {
		if failErr := worker.fail(ctx, job, "attachment_unavailable"); failErr != nil {
			return true, errors.Join(err, failErr)
		}
		return true, err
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
	provider := worker.providers[job.Provider]
	if provider == nil {
		err := errNotConfigured
		if failErr := worker.fail(ctx, job, "provider_unavailable"); failErr != nil {
			return true, errors.Join(err, failErr)
		}
		return true, err
	}
	sent, err := provider.SendMessage(ctx, job.AccountID, job.ProviderThreadID, raw)
	if err != nil {
		markFailure := worker.fail
		if errors.Is(err, errProviderDeliveryUnknown) {
			markFailure = worker.markUnknown
		}
		if failErr := markFailure(ctx, job, deliveryErrorCode(err)); failErr != nil {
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

func (worker *OutboxWorker) markUnknown(ctx context.Context, job outboxJob, code string) error {
	transaction, err := worker.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("start unknown outgoing delivery: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	if _, err := transaction.Exec(ctx, `UPDATE outbox SET state = 'failed', last_error_code = $2, updated_at = now()
		WHERE id = $1 AND state = 'sending'`, job.ID, code); err != nil {
		return fmt.Errorf("mark unknown outgoing queue item: %w", err)
	}
	if _, err := transaction.Exec(ctx, `UPDATE messages SET delivery_state = 'unknown' WHERE id = $1`, job.MessageID); err != nil {
		return fmt.Errorf("mark unknown outgoing message: %w", err)
	}
	if err := transaction.Commit(ctx); err != nil {
		return fmt.Errorf("commit unknown outgoing delivery: %w", err)
	}
	worker.store.publish(job.UserID, Event{Type: "outbox.unknown", ID: job.ConversationID})
	return nil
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
	SELECT o.id::text, o.user_id::text, o.mail_account_id::text, a.provider, o.conversation_id::text,
		o.thread_id::text, o.message_id::text, COALESCE(o.draft_id::text, ''), COALESCE(o.draft_revision::text, ''),
		COALESCE(t.provider_thread_id, ''),
		COALESCE(NULLIF(a.display_name, ''), a.address), a.address, o.recipients, o.cc_recipients, o.bcc_recipients, o.subject, o.text_body, o.html_body,
		o.attachment_upload_ids::text[],
		COALESCE(reply.message_id_header, ''), COALESCE(reply.reference_headers, '{}'::text[]), o.created_at
	FROM claimed o
	JOIN mail_accounts a ON a.id = o.mail_account_id
	JOIN threads t ON t.id = o.thread_id
	JOIN messages m ON m.id = o.message_id
	LEFT JOIN messages reply ON reply.id = o.reply_to_message_id`).Scan(
		&job.ID, &job.UserID, &job.AccountID, &job.Provider, &job.ConversationID, &job.ThreadID, &job.MessageID, &job.DraftID, &job.DraftRevision,
		&job.ProviderThreadID, &job.FromName, &job.FromAddress, &recipients, &cc, &bcc, &job.Subject, &job.Body, &job.HTML, &job.AttachmentIDs,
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

func (worker *OutboxWorker) loadAttachments(ctx context.Context, job outboxJob) ([]outgoingAttachment, error) {
	if !validAttachmentIDs(job.AttachmentIDs) {
		return nil, errInvalid
	}
	if len(job.AttachmentIDs) == 0 {
		return nil, nil
	}
	rows, err := worker.pool.Query(ctx, `SELECT id::text, file_name, byte_size, content_type, content, is_inline
		FROM attachment_uploads WHERE user_id::text = $1 AND id::text = ANY($2)`, job.UserID, job.AttachmentIDs)
	if err != nil {
		return nil, fmt.Errorf("load outgoing attachments: %w", err)
	}
	defer rows.Close()
	byID := make(map[string]outgoingAttachment, len(job.AttachmentIDs))
	var total int64
	for rows.Next() {
		var attachment outgoingAttachment
		if err := rows.Scan(&attachment.ID, &attachment.Name, &attachment.Size, &attachment.Type, &attachment.Data, &attachment.Inline); err != nil {
			return nil, fmt.Errorf("scan outgoing attachment: %w", err)
		}
		if attachment.Inline {
			attachment.ContentID = "kern-" + attachment.ID
		}
		if int64(len(attachment.Data)) != attachment.Size {
			return nil, errInvalid
		}
		total += attachment.Size
		byID[attachment.ID] = attachment
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load outgoing attachments: %w", err)
	}
	if len(byID) != len(job.AttachmentIDs) || total > maxOutgoingAttachmentSize {
		return nil, errInvalid
	}
	attachments := make([]outgoingAttachment, 0, len(job.AttachmentIDs))
	for _, id := range job.AttachmentIDs {
		attachments = append(attachments, byID[id])
	}
	return attachments, nil
}

func buildRFCMessage(job outboxJob) ([]byte, string, error) {
	if !validHeaderValue(job.Subject) || !validMailbox(job.FromAddress) || !validDisplayName(job.FromName) || !validEnvelope(job.Recipients, job.CC, job.BCC) {
		return nil, "", errInvalid
	}
	if err := validateOutgoingAttachments(job.Attachments); err != nil {
		return nil, "", err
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
	if len(job.Attachments) > 0 {
		inlineAttachments, regularAttachments := splitOutgoingAttachments(job.Attachments)
		job.HTML = restoreInlineImageSources(job.HTML, inlineAttachments)
		mediaType := "mixed"
		if len(regularAttachments) == 0 {
			mediaType = "related"
		}
		writer := multipart.NewWriter(&message)
		if err := writer.SetBoundary("kern-" + mediaType + "-" + strings.ReplaceAll(job.ID, "-", "")); err != nil {
			return nil, "", fmt.Errorf("set outgoing MIME boundary: %w", err)
		}
		writeMailHeader(&message, "Content-Type", `multipart/`+mediaType+`; boundary="`+writer.Boundary()+`"`)
		message.WriteString("\r\n")
		if mediaType == "mixed" && len(inlineAttachments) > 0 {
			if err := writeRelatedPart(writer, job, inlineAttachments); err != nil {
				return nil, "", err
			}
		} else {
			if err := writeMessageBody(writer, job); err != nil {
				return nil, "", err
			}
		}
		if mediaType == "related" {
			for _, attachment := range inlineAttachments {
				if err := writeAttachmentPart(writer, attachment); err != nil {
					return nil, "", err
				}
			}
		}
		for _, attachment := range regularAttachments {
			if err := writeAttachmentPart(writer, attachment); err != nil {
				return nil, "", err
			}
		}
		if err := writer.Close(); err != nil {
			return nil, "", fmt.Errorf("finish outgoing MIME message: %w", err)
		}
		return message.Bytes(), messageID, nil
	}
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

func validateOutgoingAttachments(attachments []outgoingAttachment) error {
	if len(attachments) > maxOutgoingAttachments {
		return errInvalid
	}
	var total int64
	for _, attachment := range attachments {
		if !validAttachmentUpload(attachment.Name, attachment.Type, attachment.Data) || int64(len(attachment.Data)) != attachment.Size ||
			attachment.Inline && (!strings.HasPrefix(strings.ToLower(attachment.Type), "image/") || !validContentID(attachment.ContentID)) {
			return errInvalid
		}
		total += attachment.Size
		if total > maxOutgoingAttachmentSize {
			return errInvalid
		}
	}
	return nil
}

func writeAttachmentPart(writer *multipart.Writer, attachment outgoingAttachment) error {
	mediaType, parameters, err := mime.ParseMediaType(attachment.Type)
	if err != nil {
		return errInvalid
	}
	header := make(textproto.MIMEHeader)
	header.Set("Content-Type", mime.FormatMediaType(mediaType, parameters))
	disposition := "attachment"
	if attachment.Inline {
		disposition = "inline"
		header.Set("Content-ID", "<"+attachment.ContentID+">")
	}
	header.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": attachment.Name}))
	header.Set("Content-Transfer-Encoding", "base64")
	part, err := writer.CreatePart(header)
	if err != nil {
		return fmt.Errorf("create outgoing attachment: %w", err)
	}
	for len(attachment.Data) > 0 {
		chunkSize := min(len(attachment.Data), 57)
		var encoded [76]byte
		encodedSize := base64.StdEncoding.EncodedLen(chunkSize)
		base64.StdEncoding.Encode(encoded[:encodedSize], attachment.Data[:chunkSize])
		if _, err := part.Write(encoded[:encodedSize]); err != nil {
			return fmt.Errorf("encode outgoing attachment: %w", err)
		}
		if _, err := io.WriteString(part, "\r\n"); err != nil {
			return fmt.Errorf("encode outgoing attachment: %w", err)
		}
		attachment.Data = attachment.Data[chunkSize:]
	}
	return nil
}

func splitOutgoingAttachments(attachments []outgoingAttachment) ([]outgoingAttachment, []outgoingAttachment) {
	inline := make([]outgoingAttachment, 0, len(attachments))
	regular := make([]outgoingAttachment, 0, len(attachments))
	for _, attachment := range attachments {
		if attachment.Inline {
			inline = append(inline, attachment)
		} else {
			regular = append(regular, attachment)
		}
	}
	return inline, regular
}

func validContentID(value string) bool {
	if value == "" || len(value) > 998 {
		return false
	}
	for _, character := range value {
		if character <= 32 || character >= 127 || strings.ContainsRune(`<>"'\\`, character) {
			return false
		}
	}
	return true
}

func restoreInlineImageSources(source string, attachments []outgoingAttachment) string {
	for _, attachment := range attachments {
		attribute := `data-kern-content-id="` + attachment.ContentID + `"`
		source = strings.ReplaceAll(source, attribute, `src="cid:`+attachment.ContentID+`" `+attribute)
	}
	return source
}

func writeRelatedPart(writer *multipart.Writer, job outboxJob, attachments []outgoingAttachment) error {
	boundary := "kern-related-" + strings.ReplaceAll(job.ID, "-", "")
	header := make(textproto.MIMEHeader)
	header.Set("Content-Type", `multipart/related; boundary="`+boundary+`"`)
	part, err := writer.CreatePart(header)
	if err != nil {
		return fmt.Errorf("create outgoing related content: %w", err)
	}
	related := multipart.NewWriter(part)
	if err := related.SetBoundary(boundary); err != nil {
		return fmt.Errorf("set outgoing related boundary: %w", err)
	}
	if err := writeMessageBody(related, job); err != nil {
		return err
	}
	for _, attachment := range attachments {
		if err := writeAttachmentPart(related, attachment); err != nil {
			return err
		}
	}
	if err := related.Close(); err != nil {
		return fmt.Errorf("finish outgoing related content: %w", err)
	}
	return nil
}

func writeMessageBody(writer *multipart.Writer, job outboxJob) error {
	if job.HTML == "" {
		return writeMIMEPart(writer, `text/plain; charset="UTF-8"`, job.Body)
	}
	boundary := "kern-alternative-" + strings.ReplaceAll(job.ID, "-", "")
	header := make(textproto.MIMEHeader)
	header.Set("Content-Type", `multipart/alternative; boundary="`+boundary+`"`)
	part, err := writer.CreatePart(header)
	if err != nil {
		return fmt.Errorf("create outgoing alternative: %w", err)
	}
	alternative := multipart.NewWriter(part)
	if err := alternative.SetBoundary(boundary); err != nil {
		return fmt.Errorf("set outgoing alternative boundary: %w", err)
	}
	if err := writeMIMEPart(alternative, `text/plain; charset="UTF-8"`, job.Body); err != nil {
		return err
	}
	if err := writeMIMEPart(alternative, `text/html; charset="UTF-8"`, job.HTML); err != nil {
		return err
	}
	if err := alternative.Close(); err != nil {
		return fmt.Errorf("finish outgoing alternative: %w", err)
	}
	return nil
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
	if !sent.DeferredIdentity && (sent.ID == "" || sent.ThreadID == "") {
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
	if !sent.DeferredIdentity {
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
	}
	command, err := transaction.Exec(ctx, `UPDATE outbox SET state = 'sent', provider_message_id = NULLIF($2, ''),
		last_error_code = NULL, updated_at = now() WHERE id = $1 AND state = 'sending'`, job.ID, sent.ID)
	if err != nil {
		return fmt.Errorf("complete outgoing queue item: %w", err)
	}
	if command.RowsAffected() != 1 {
		return errors.New("outgoing queue item changed during delivery")
	}
	if _, err := transaction.Exec(ctx, `UPDATE messages SET provider_message_id = NULLIF($2, ''), message_id_header = $3,
		delivery_state = 'sent', provider_labels = $4 WHERE id = $1`, job.MessageID, sent.ID, messageIDHeader, sent.LabelIDs); err != nil {
		return fmt.Errorf("complete outgoing message: %w", err)
	}
	if job.DraftID != "" && job.DraftRevision != "" {
		if _, err := transaction.Exec(ctx, `DELETE FROM drafts WHERE user_id = $1 AND id = $2 AND revision::text = $3`,
			job.UserID, job.DraftID, job.DraftRevision); err != nil {
			return fmt.Errorf("clear sent draft: %w", err)
		}
	} else if _, err := transaction.Exec(ctx, `DELETE FROM drafts WHERE user_id = $1 AND conversation_id = $2`, job.UserID, job.ConversationID); err != nil {
		return fmt.Errorf("clear legacy sent draft: %w", err)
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
		UPDATE messages m SET delivery_state = 'unknown' FROM failed f WHERE m.id = f.message_id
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
	case errors.Is(err, errProviderDeliveryUnknown):
		return "delivery_unknown"
	case errors.Is(err, errProviderAuthorization):
		return "authorization"
	case errors.Is(err, errProviderRateLimit):
		return "rate_limit"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "provider"
	}
}
