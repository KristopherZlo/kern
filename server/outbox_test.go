package main

import (
	"bytes"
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

func TestOutboxWorkerStoresProviderAcceptance(t *testing.T) {
	fixture := newPostgresFixture(t)
	ctx := t.Context()
	if _, err := fixture.store.pool.Exec(ctx, `UPDATE messages SET message_id_header = '<reply@example.com>',
		reference_headers = ARRAY['<first@example.com>'] WHERE id = $1`, fixture.firstMessageID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.SaveDraft(ctx, fixture.userID, fixture.conversationID, Draft{
		AccountID: fixture.accountID, Recipients: []Recipient{{Address: "alex@example.com"}}, Subject: "Project status", Body: "Reply body", HTML: "<p>Reply <strong>body</strong></p>",
	}); err != nil {
		t.Fatal(err)
	}
	queued, err := fixture.store.CreateOutgoing(ctx, fixture.userID, OutgoingMessage{
		ConversationID: fixture.conversationID, ThreadID: fixture.threadID, ReplyToID: fixture.firstMessageID,
		AccountID: fixture.accountID, Recipients: []Recipient{{Name: "Alex Example", Address: "alex@example.com"}},
		CC: []Recipient{{Name: "Lee", Address: "lee@example.org"}}, BCC: []Recipient{{Name: "Pat", Address: "pat@example.org"}},
		Subject: "Project status", Body: "Reply body", HTML: "<p>Reply <strong>body</strong></p>",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.pool.Exec(ctx, `UPDATE outbox SET send_at = now() - interval '1 second' WHERE id = $1`, queued.OutboxID); err != nil {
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
		!strings.Contains(string(provider.sentRaw), "multipart/alternative") ||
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
}
