package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"testing"
	"time"
)

func TestBuildRFCMessageKeepsThreadHeaders(t *testing.T) {
	job := outboxJob{
		ID: "1173f8f2-4c70-45b1-96d4-c1bfd61e44e0", FromName: "Owner Example", FromAddress: "owner@example.com",
		Recipients: []Recipient{{Name: "Alex Example", Address: "alex@example.com"}, {Name: "Sami Öster", Address: "sami@example.net"}},
		CC:         []Recipient{{Name: "Lee", Address: "lee@example.org"}},
		BCC:        []Recipient{{Name: "Pat", Address: "pat@example.org"}},
		Subject:    "Project status – August", Body: "First line\nSecond line", ReplyMessageID: "<reply@example.com>",
		References: []string{"<first@example.com>", "bad value", "<reply@example.com>"},
		CreatedAt:  time.Date(2026, time.August, 15, 12, 30, 0, 0, time.UTC),
	}
	raw, messageID, err := buildRFCMessage(job)
	if err != nil {
		t.Fatal(err)
	}
	message, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	decodedSubject, err := new(mime.WordDecoder).DecodeHeader(message.Header.Get("Subject"))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(quotedprintable.NewReader(message.Body))
	if err != nil {
		t.Fatal(err)
	}
	if decodedSubject != job.Subject || string(body) != "First line\r\nSecond line" {
		t.Fatalf("decoded subject is %q and body is %q", decodedSubject, body)
	}
	if message.Header.Get("Message-ID") != messageID || message.Header.Get("In-Reply-To") != job.ReplyMessageID {
		t.Fatalf("thread headers are %#v", message.Header)
	}
	if references := message.Header.Get("References"); references != "<first@example.com> <reply@example.com>" {
		t.Fatalf("references are %q", references)
	}
	to, err := mail.ParseAddressList(message.Header.Get("To"))
	if err != nil || len(to) != 2 {
		t.Fatalf("recipients are %#v, error is %v", to, err)
	}
	if cc := message.Header.Get("Cc"); !strings.Contains(cc, "lee@example.org") {
		t.Fatalf("CC header is %q", cc)
	}
	if bcc := message.Header.Get("Bcc"); !strings.Contains(bcc, "pat@example.org") {
		t.Fatalf("BCC header is %q", bcc)
	}
}

func TestBuildRFCMessageIncludesRichAlternative(t *testing.T) {
	job := outboxJob{
		ID: "1173f8f2-4c70-45b1-96d4-c1bfd61e44e0", FromName: "Owner", FromAddress: "owner@example.com",
		Recipients: []Recipient{{Address: "alex@example.com"}}, Subject: "Rich message",
		Body: "Important link", HTML: `<p><strong>Important</strong> <a href="https://example.com">link</a></p>`,
		CreatedAt: time.Date(2026, time.August, 15, 12, 30, 0, 0, time.UTC),
	}
	raw, _, err := buildRFCMessage(job)
	if err != nil {
		t.Fatal(err)
	}
	message, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	mediaType, parameters, err := mime.ParseMediaType(message.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/alternative" {
		t.Fatalf("content type is %q, parameters are %#v, error is %v", mediaType, parameters, err)
	}
	reader := multipart.NewReader(message.Body, parameters["boundary"])
	plainPart, err := reader.NextPart()
	if err != nil || plainPart.Header.Get("Content-Type") != `text/plain; charset="UTF-8"` {
		t.Fatalf("plain part is %#v, error is %v", plainPart, err)
	}
	plain, err := io.ReadAll(quotedprintable.NewReader(plainPart))
	if err != nil || string(plain) != job.Body {
		t.Fatalf("plain body is %q, error is %v", plain, err)
	}
	richPart, err := reader.NextPart()
	if err != nil || richPart.Header.Get("Content-Type") != `text/html; charset="UTF-8"` {
		t.Fatalf("rich part is %#v, error is %v", richPart, err)
	}
	rich, err := io.ReadAll(quotedprintable.NewReader(richPart))
	if err != nil || string(rich) != job.HTML {
		t.Fatalf("rich body is %q, error is %v", rich, err)
	}
}

func TestBuildRFCMessageIncludesAttachment(t *testing.T) {
	attachmentData := []byte("attachment content")
	job := outboxJob{
		ID: "1173f8f2-4c70-45b1-96d4-c1bfd61e44e0", FromName: "Owner", FromAddress: "owner@example.com",
		Recipients: []Recipient{{Address: "alex@example.com"}}, Subject: "Message with file",
		Body: "See the file", HTML: "<p>See the <strong>file</strong></p>",
		Attachments: []outgoingAttachment{{Attachment: Attachment{ID: "upload-1", Name: "report.txt",
			Size: int64(len(attachmentData)), Type: "text/plain; charset=utf-8"}, Data: attachmentData}},
		CreatedAt: time.Date(2026, time.August, 15, 12, 30, 0, 0, time.UTC),
	}
	raw, _, err := buildRFCMessage(job)
	if err != nil {
		t.Fatal(err)
	}
	message, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	mediaType, parameters, err := mime.ParseMediaType(message.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/mixed" {
		t.Fatalf("content type is %q, parameters are %#v, error is %v", mediaType, parameters, err)
	}
	reader := multipart.NewReader(message.Body, parameters["boundary"])
	bodyPart, err := reader.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	bodyType, bodyParameters, err := mime.ParseMediaType(bodyPart.Header.Get("Content-Type"))
	if err != nil || bodyType != "multipart/alternative" {
		t.Fatalf("body type is %q, parameters are %#v, error is %v", bodyType, bodyParameters, err)
	}
	attachmentPart, err := reader.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, attachmentPart))
	if err != nil || !bytes.Equal(decoded, attachmentData) || attachmentPart.FileName() != "report.txt" {
		t.Fatalf("attachment name is %q, body is %q, error is %v", attachmentPart.FileName(), decoded, err)
	}
}

func TestBuildRFCMessageIncludesInlineImage(t *testing.T) {
	imageData := []byte("image content")
	contentID := "kern-upload-1"
	job := outboxJob{
		ID: "1173f8f2-4c70-45b1-96d4-c1bfd61e44e0", FromName: "Owner", FromAddress: "owner@example.com",
		Recipients: []Recipient{{Address: "alex@example.com"}}, Subject: "Message with image",
		Body: "See the image", HTML: `<p>See the image</p><img data-kern-content-id="kern-upload-1" alt="Diagram">`,
		Attachments: []outgoingAttachment{{Attachment: Attachment{ID: "upload-1", Name: "diagram.png",
			Size: int64(len(imageData)), Type: "image/png", Inline: true, ContentID: contentID}, Data: imageData}},
		CreatedAt: time.Date(2026, time.August, 15, 12, 30, 0, 0, time.UTC),
	}
	raw, _, err := buildRFCMessage(job)
	if err != nil {
		t.Fatal(err)
	}
	message, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	mediaType, parameters, err := mime.ParseMediaType(message.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/related" {
		t.Fatalf("content type is %q, parameters are %#v, error is %v", mediaType, parameters, err)
	}
	reader := multipart.NewReader(message.Body, parameters["boundary"])
	bodyPart, err := reader.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	_, bodyParameters, err := mime.ParseMediaType(bodyPart.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	alternative := multipart.NewReader(bodyPart, bodyParameters["boundary"])
	if _, err := alternative.NextPart(); err != nil {
		t.Fatal(err)
	}
	richPart, err := alternative.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	rich, err := io.ReadAll(quotedprintable.NewReader(richPart))
	if err != nil || !strings.Contains(string(rich), `src="cid:`+contentID+`"`) || strings.Count(string(rich), "data-kern-content-id") != 1 {
		t.Fatalf("rich body is %q, error is %v", rich, err)
	}
	imagePart, err := reader.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, imagePart))
	if err != nil || !bytes.Equal(decoded, imageData) || imagePart.Header.Get("Content-ID") != "<"+contentID+">" ||
		!strings.HasPrefix(imagePart.Header.Get("Content-Disposition"), "inline") {
		t.Fatalf("inline headers are %#v, body is %q, error is %v", imagePart.Header, decoded, err)
	}
}

func TestBuildRFCMessageNestsInlineImageWithFile(t *testing.T) {
	job := outboxJob{
		ID: "1173f8f2-4c70-45b1-96d4-c1bfd61e44e0", FromName: "Owner", FromAddress: "owner@example.com",
		Recipients: []Recipient{{Address: "alex@example.com"}}, Subject: "Image and file", Body: "See both",
		HTML: `<p>See both</p><img data-kern-content-id="kern-image">`,
		Attachments: []outgoingAttachment{
			{Attachment: Attachment{Name: "diagram.png", Size: 5, Type: "image/png", Inline: true, ContentID: "kern-image"}, Data: []byte("image")},
			{Attachment: Attachment{Name: "report.txt", Size: 4, Type: "text/plain"}, Data: []byte("file")},
		},
		CreatedAt: time.Date(2026, time.August, 15, 12, 30, 0, 0, time.UTC),
	}
	raw, _, err := buildRFCMessage(job)
	if err != nil {
		t.Fatal(err)
	}
	message, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	mediaType, parameters, err := mime.ParseMediaType(message.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/mixed" {
		t.Fatalf("content type is %q, parameters are %#v, error is %v", mediaType, parameters, err)
	}
	reader := multipart.NewReader(message.Body, parameters["boundary"])
	relatedPart, err := reader.NextPart()
	if err != nil || !strings.HasPrefix(relatedPart.Header.Get("Content-Type"), "multipart/related;") {
		t.Fatalf("related part is %#v, error is %v", relatedPart, err)
	}
	filePart, err := reader.NextPart()
	if err != nil || filePart.FileName() != "report.txt" {
		t.Fatalf("file part is %#v, error is %v", filePart, err)
	}
}

func TestBuildRFCMessageRejectsInvalidAttachment(t *testing.T) {
	job := outboxJob{
		ID: "1173f8f2-4c70-45b1-96d4-c1bfd61e44e0", FromName: "Owner", FromAddress: "owner@example.com",
		Recipients: []Recipient{{Address: "alex@example.com"}}, Subject: "Invalid file", Body: "Body",
		Attachments: []outgoingAttachment{{Attachment: Attachment{Name: "report\r\n.txt", Size: 2, Type: "text/plain"}, Data: []byte("x")}},
		CreatedAt:   time.Date(2026, time.August, 15, 12, 30, 0, 0, time.UTC),
	}
	if _, _, err := buildRFCMessage(job); !errors.Is(err, errInvalid) {
		t.Fatalf("invalid attachment error is %v", err)
	}
}

func TestOutboxWorkerStoresProviderAcceptance(t *testing.T) {
	fixture := newPostgresFixture(t)
	ctx := t.Context()
	if _, err := fixture.store.pool.Exec(ctx, `UPDATE messages SET message_id_header = '<reply@example.com>',
		reference_headers = ARRAY['<first@example.com>'] WHERE id = $1`, fixture.firstMessageID); err != nil {
		t.Fatal(err)
	}
	upload, err := fixture.store.CreateAttachmentUpload(ctx, fixture.userID, "status.txt", "text/plain", []byte("status attachment"), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.SaveDraft(ctx, fixture.userID, fixture.conversationID, Draft{
		AccountID: fixture.accountID, Recipients: []Recipient{{Address: "alex@example.com"}}, Subject: "Project status", Body: "Reply body", HTML: "<p>Reply <strong>body</strong></p>",
		AttachmentIDs: []string{upload.ID},
	}); err != nil {
		t.Fatal(err)
	}
	queued, err := fixture.store.CreateOutgoing(ctx, fixture.userID, OutgoingMessage{
		ConversationID: fixture.conversationID, ThreadID: fixture.threadID, ReplyToID: fixture.firstMessageID,
		AccountID: fixture.accountID, Recipients: []Recipient{{Name: "Alex Example", Address: "alex@example.com"}},
		CC: []Recipient{{Name: "Lee", Address: "lee@example.org"}}, BCC: []Recipient{{Name: "Pat", Address: "pat@example.org"}},
		Subject: "Project status", Body: "Reply body", HTML: "<p>Reply <strong>body</strong></p>",
		AttachmentIDs: []string{upload.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.pool.Exec(ctx, `UPDATE outbox SET send_at = now() - interval '1 second' WHERE id = $1`, queued.OutboxID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.pool.Exec(ctx, `UPDATE attachment_uploads SET expires_at = now() - interval '1 second' WHERE id = $1`, upload.ID); err != nil {
		t.Fatal(err)
	}
	provider := &fakeMailProvider{sendResult: ProviderSentMessage{ID: "sent-message-1", ThreadID: "provider-thread-1", LabelIDs: []string{"SENT"}}}
	worker := NewOutboxWorker(fixture.store.pool, provider, fixture.store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	processed, err := worker.SendNext(ctx)
	if err != nil || !processed {
		t.Fatalf("processed is %t, error is %v", processed, err)
	}
	if provider.sentAccountID != fixture.accountID || provider.sentThreadID != "provider-thread-1" ||
		!strings.Contains(string(provider.sentRaw), "In-Reply-To: <reply@example.com>") ||
		!strings.Contains(string(provider.sentRaw), "Cc: \"Lee\" <lee@example.org>") ||
		!strings.Contains(string(provider.sentRaw), "Bcc: \"Pat\" <pat@example.org>") ||
		!strings.Contains(string(provider.sentRaw), "multipart/mixed") ||
		!strings.Contains(string(provider.sentRaw), "filename=status.txt") ||
		!strings.Contains(string(provider.sentRaw), "<strong>body</strong>") {
		t.Fatalf("provider call used account %q, thread %q, raw %q", provider.sentAccountID, provider.sentThreadID, provider.sentRaw)
	}
	var outboxState, providerMessageID, deliveryState, storedMessageID string
	var draftCount int
	err = fixture.store.pool.QueryRow(ctx, `SELECT o.state, o.provider_message_id, m.delivery_state,
		m.message_id_header, (SELECT count(*) FROM drafts WHERE user_id = $3 AND conversation_id = $4)
		FROM outbox o JOIN messages m ON m.id = o.message_id WHERE o.id = $1 AND m.id = $2`,
		queued.OutboxID, queued.Message.ID, fixture.userID, fixture.conversationID).Scan(
		&outboxState, &providerMessageID, &deliveryState, &storedMessageID, &draftCount)
	if err != nil {
		t.Fatal(err)
	}
	if outboxState != "sent" || providerMessageID != "sent-message-1" || deliveryState != "sent" || storedMessageID == "" || draftCount != 0 {
		t.Fatalf("stored delivery is outbox=%q provider=%q delivery=%q message-id=%q drafts=%d",
			outboxState, providerMessageID, deliveryState, storedMessageID, draftCount)
	}
}

func TestOutboxWorkerRoutesMicrosoftAcceptanceWithoutProviderIdentifiers(t *testing.T) {
	fixture := newPostgresFixture(t)
	ctx := t.Context()
	if _, err := fixture.store.pool.Exec(ctx, `UPDATE mail_accounts SET provider = 'microsoft' WHERE id = $1`, fixture.accountID); err != nil {
		t.Fatal(err)
	}
	queued, err := fixture.store.CreateOutgoing(ctx, fixture.userID, OutgoingMessage{
		ConversationID: fixture.conversationID, ThreadID: fixture.threadID, AccountID: fixture.accountID,
		Recipients: []Recipient{{Address: "alex@example.com"}}, Subject: "Microsoft status", Body: "Reply body",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.pool.Exec(ctx, `UPDATE outbox SET send_at = now() - interval '1 second' WHERE id = $1`, queued.OutboxID); err != nil {
		t.Fatal(err)
	}
	google := &fakeMailProvider{sendErr: errors.New("Google must not receive Microsoft mail")}
	microsoft := &fakeMailProvider{sendResult: ProviderSentMessage{LabelIDs: []string{"SENT"}, DeferredIdentity: true}}
	worker := NewMultiProviderOutboxWorker(fixture.store.pool, map[string]MailProvider{"google": google, "microsoft": microsoft},
		fixture.store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if processed, err := worker.SendNext(ctx); err != nil || !processed {
		t.Fatalf("processed is %t, error is %v", processed, err)
	}
	if microsoft.sentAccountID != fixture.accountID || len(google.sentRaw) != 0 {
		t.Fatalf("Microsoft call is account %q; Google MIME is %q", microsoft.sentAccountID, google.sentRaw)
	}
	var outboxState, deliveryState, messageIDHeader string
	var providerMessageID *string
	if err := fixture.store.pool.QueryRow(ctx, `SELECT o.state, o.provider_message_id, m.delivery_state, m.message_id_header
		FROM outbox o JOIN messages m ON m.id = o.message_id WHERE o.id = $1`, queued.OutboxID).Scan(
		&outboxState, &providerMessageID, &deliveryState, &messageIDHeader); err != nil {
		t.Fatal(err)
	}
	if outboxState != "sent" || providerMessageID != nil || deliveryState != "sent" || messageIDHeader == "" {
		t.Fatalf("Microsoft delivery is outbox=%q provider=%v delivery=%q message-id=%q",
			outboxState, providerMessageID, deliveryState, messageIDHeader)
	}
}

func TestOutboxWorkerKeepsDraftAfterProviderFailure(t *testing.T) {
	fixture := newPostgresFixture(t)
	ctx := t.Context()
	if _, err := fixture.store.SaveDraft(ctx, fixture.userID, fixture.conversationID, Draft{
		AccountID: fixture.accountID, Recipients: []Recipient{{Address: "alex@example.com"}}, Subject: "Project status", Body: "Reply body",
	}); err != nil {
		t.Fatal(err)
	}
	queued, err := fixture.store.CreateOutgoing(ctx, fixture.userID, OutgoingMessage{
		ConversationID: fixture.conversationID, ThreadID: fixture.threadID, AccountID: fixture.accountID,
		Recipients: []Recipient{{Address: "alex@example.com"}}, Subject: "Project status", Body: "Reply body",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.pool.Exec(ctx, `UPDATE outbox SET send_at = now() - interval '1 second' WHERE id = $1`, queued.OutboxID); err != nil {
		t.Fatal(err)
	}
	provider := &fakeMailProvider{sendErr: errors.New("provider unavailable")}
	worker := NewOutboxWorker(fixture.store.pool, provider, fixture.store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if processed, err := worker.SendNext(ctx); !processed || err == nil {
		t.Fatalf("processed is %t, error is %v", processed, err)
	}
	var outboxState, deliveryState, storedMessageID string
	var draftCount int
	if err := fixture.store.pool.QueryRow(ctx, `SELECT o.state, m.delivery_state, COALESCE(m.message_id_header, ''),
		(SELECT count(*) FROM drafts WHERE user_id = $3 AND conversation_id = $4)
		FROM outbox o JOIN messages m ON m.id = o.message_id WHERE o.id = $1 AND m.id = $2`,
		queued.OutboxID, queued.Message.ID, fixture.userID, fixture.conversationID).Scan(&outboxState, &deliveryState, &storedMessageID, &draftCount); err != nil {
		t.Fatal(err)
	}
	if outboxState != "failed" || deliveryState != "failed" || storedMessageID == "" || draftCount != 1 {
		t.Fatalf("failed delivery is outbox=%q delivery=%q message-id=%q drafts=%d", outboxState, deliveryState, storedMessageID, draftCount)
	}
	if _, err := fixture.store.pool.Exec(ctx, `UPDATE outbox SET state = 'sending', last_error_code = NULL,
		updated_at = now() - interval '3 minutes' WHERE id = $1`, queued.OutboxID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.pool.Exec(ctx, `UPDATE messages SET delivery_state = 'waiting' WHERE id = $1`, queued.Message.ID); err != nil {
		t.Fatal(err)
	}
	worker.failUnknownDeliveries(ctx)
	var unknownCode string
	if err := fixture.store.pool.QueryRow(ctx, `SELECT state, last_error_code FROM outbox WHERE id = $1`, queued.OutboxID).Scan(&outboxState, &unknownCode); err != nil {
		t.Fatal(err)
	}
	if outboxState != "failed" || unknownCode != "delivery_unknown" {
		t.Fatalf("unknown delivery is state=%q code=%q", outboxState, unknownCode)
	}
	if err := fixture.store.pool.QueryRow(ctx, `SELECT delivery_state FROM messages WHERE id = $1`, queued.Message.ID).Scan(&deliveryState); err != nil || deliveryState != "unknown" {
		t.Fatalf("unknown message delivery is %q, error is %v", deliveryState, err)
	}
}

func TestOutboxWorkerMarksAmbiguousProviderFailureUnknown(t *testing.T) {
	fixture := newPostgresFixture(t)
	ctx := t.Context()
	queued, err := fixture.store.CreateOutgoing(ctx, fixture.userID, OutgoingMessage{
		SubmissionID: "submission-unknown-send", ConversationID: fixture.conversationID, ThreadID: fixture.threadID,
		AccountID: fixture.accountID, Recipients: []Recipient{{Address: "alex@example.com"}}, Subject: "Project status", Body: "Reply body",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.pool.Exec(ctx, `UPDATE outbox SET send_at = now() - interval '1 second' WHERE id = $1`, queued.OutboxID); err != nil {
		t.Fatal(err)
	}
	provider := &fakeMailProvider{sendErr: errors.Join(errProviderDeliveryUnknown, errors.New("connection ended without a response"))}
	worker := NewOutboxWorker(fixture.store.pool, provider, fixture.store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if processed, err := worker.SendNext(ctx); !processed || !errors.Is(err, errProviderDeliveryUnknown) {
		t.Fatalf("processed is %t, error is %v", processed, err)
	}
	var state, code, delivery string
	if err := fixture.store.pool.QueryRow(ctx, `SELECT o.state, o.last_error_code, m.delivery_state
		FROM outbox o JOIN messages m ON m.id = o.message_id WHERE o.id = $1`, queued.OutboxID).Scan(&state, &code, &delivery); err != nil {
		t.Fatal(err)
	}
	if state != "failed" || code != "delivery_unknown" || delivery != "unknown" {
		t.Fatalf("unknown delivery is state=%q code=%q delivery=%q", state, code, delivery)
	}
}

func TestOutboxWorkerKeepsDraftSavedAfterQueueing(t *testing.T) {
	fixture := newPostgresFixture(t)
	ctx := t.Context()
	initial, err := fixture.store.SaveDraft(ctx, fixture.userID, fixture.conversationID, Draft{
		AccountID: fixture.accountID, ThreadID: fixture.threadID, Recipients: []Recipient{{Address: "alex@example.com"}},
		Subject: "Project status", Body: "Queued body",
	})
	if err != nil {
		t.Fatal(err)
	}
	queued, err := fixture.store.CreateOutgoing(ctx, fixture.userID, OutgoingMessage{
		SubmissionID: "submission-newer-draft", DraftRevision: initial.Revision,
		ConversationID: fixture.conversationID, ThreadID: fixture.threadID, AccountID: fixture.accountID,
		Recipients: []Recipient{{Address: "alex@example.com"}}, Subject: "Project status", Body: "Queued body",
	})
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := fixture.store.Conversation(ctx, fixture.userID, fixture.conversationID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.SaveDraft(ctx, fixture.userID, fixture.conversationID, Draft{
		AccountID: fixture.accountID, ThreadID: fixture.threadID, Recipients: []Recipient{{Address: "alex@example.com"}},
		Subject: "Project status", Body: "Newer body", Revision: conversation.DraftRevision,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.pool.Exec(ctx, `UPDATE outbox SET send_at = now() - interval '1 second' WHERE id = $1`, queued.OutboxID); err != nil {
		t.Fatal(err)
	}
	worker := NewOutboxWorker(fixture.store.pool, &fakeMailProvider{sendResult: ProviderSentMessage{ID: "sent-newer-draft", ThreadID: "provider-thread-1", LabelIDs: []string{"SENT"}}}, fixture.store,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if processed, err := worker.SendNext(ctx); err != nil || !processed {
		t.Fatalf("processed is %t, error is %v", processed, err)
	}
	var body string
	if err := fixture.store.pool.QueryRow(ctx, `SELECT text_body FROM drafts WHERE user_id = $1 AND conversation_id = $2`, fixture.userID, fixture.conversationID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if body != "Newer body" {
		t.Fatalf("remaining draft body is %q", body)
	}
}

func TestOutboxWorkerRemovesExpiredAttachmentUploads(t *testing.T) {
	fixture := newPostgresFixture(t)
	upload, err := fixture.store.CreateAttachmentUpload(t.Context(), fixture.userID, "old.txt", "text/plain", []byte("old"), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.pool.Exec(t.Context(), `UPDATE attachment_uploads SET expires_at = now() - interval '1 second' WHERE id = $1`, upload.ID); err != nil {
		t.Fatal(err)
	}
	worker := NewOutboxWorker(fixture.store.pool, &fakeMailProvider{}, fixture.store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	worker.cleanupExpiredAttachments(t.Context())
	var count int
	if err := fixture.store.pool.QueryRow(t.Context(), `SELECT count(*) FROM attachment_uploads WHERE id = $1`, upload.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("expired upload count is %d", count)
	}
	referenced, err := fixture.store.CreateAttachmentUpload(t.Context(), fixture.userID, "draft.txt", "text/plain", []byte("draft"), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.SaveDraft(t.Context(), fixture.userID, fixture.conversationID, Draft{
		AccountID: fixture.accountID, Recipients: []Recipient{{Address: "alex@example.com"}}, Subject: "Draft", Body: "Body",
		AttachmentIDs: []string{referenced.ID},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.pool.Exec(t.Context(), `UPDATE attachment_uploads SET expires_at = now() - interval '1 second' WHERE id = $1`, referenced.ID); err != nil {
		t.Fatal(err)
	}
	worker.cleanupExpiredAttachments(t.Context())
	var expiresAt time.Time
	if err := fixture.store.pool.QueryRow(t.Context(), `SELECT expires_at FROM attachment_uploads WHERE id = $1`, referenced.ID).Scan(&expiresAt); err != nil {
		t.Fatal(err)
	}
	conversation, err := fixture.store.Conversation(t.Context(), fixture.userID, fixture.conversationID)
	if err != nil || len(conversation.DraftAttachments) != 1 || conversation.DraftAttachments[0].ID != referenced.ID {
		t.Fatalf("retained draft attachments are %#v, expiry is %v, error is %v", conversation.DraftAttachments, expiresAt, err)
	}
	if _, err := fixture.store.SaveDraft(t.Context(), fixture.userID, fixture.conversationID, Draft{
		AccountID: fixture.accountID, Recipients: []Recipient{{Address: "alex@example.com"}}, Subject: "Draft", Body: "Updated body",
		AttachmentIDs: []string{referenced.ID},
	}); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.pool.QueryRow(t.Context(), `SELECT expires_at FROM attachment_uploads WHERE id = $1`, referenced.ID).Scan(&expiresAt); err != nil {
		t.Fatal(err)
	}
	if !expiresAt.After(time.Now().UTC().Add(23 * time.Hour)) {
		t.Fatalf("refreshed expiry is %v", expiresAt)
	}
}
