package main

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"testing"
)

type fakeMailProvider struct {
	profile       ProviderProfile
	list          []ProviderMessageRef
	messages      map[string]ProviderMessage
	history       map[string]ProviderHistoryPage
	sendResult    ProviderSentMessage
	sendErr       error
	sentAccountID string
	sentThreadID  string
	sentRaw       []byte
}

type recordingPushNotifier struct {
	notifications []PushNotification
}

func (notifier *recordingPushNotifier) Trigger(notification PushNotification) {
	notifier.notifications = append(notifier.notifications, notification)
}

func TestPushNotificationClassification(t *testing.T) {
	base := ParsedMessage{SenderAddress: "sender@example.com", Labels: []string{"INBOX", "UNREAD"}}
	if !shouldNotifyMessage(base, "owner@example.com") {
		t.Fatal("new inbound Inbox mail did not notify")
	}
	for _, label := range []string{"SPAM", "TRASH", "CATEGORY_PROMOTIONS"} {
		message := base
		message.Labels = append(append([]string(nil), base.Labels...), label)
		if shouldNotifyMessage(message, "owner@example.com") {
			t.Fatalf("message with %s notified", label)
		}
	}
	base.SenderAddress = "owner@example.com"
	if shouldNotifyMessage(base, "owner@example.com") {
		t.Fatal("outgoing message notified")
	}
}

func (provider *fakeMailProvider) Profile(context.Context, string) (ProviderProfile, error) {
	return provider.profile, nil
}

func (provider *fakeMailProvider) ListMessages(context.Context, string, string, int) (ProviderMessagePage, error) {
	return ProviderMessagePage{Messages: provider.list}, nil
}

func (provider *fakeMailProvider) GetMessage(_ context.Context, _, messageID string) (ProviderMessage, error) {
	message, ok := provider.messages[messageID]
	if !ok {
		return ProviderMessage{}, errors.New("missing fake message")
	}
	return message, nil
}

func (*fakeMailProvider) GetOriginal(context.Context, string, string) ([]byte, error) {
	return nil, nil
}

func (provider *fakeMailProvider) ListHistory(_ context.Context, _, cursor, _ string) (ProviderHistoryPage, error) {
	history, ok := provider.history[cursor]
	if !ok {
		return ProviderHistoryPage{HistoryID: cursor}, nil
	}
	return history, nil
}

func (*fakeMailProvider) ModifyMessages(context.Context, string, []string, []string, []string) error {
	return nil
}

func (provider *fakeMailProvider) SendMessage(_ context.Context, accountID, threadID string, raw []byte) (ProviderSentMessage, error) {
	provider.sentAccountID = accountID
	provider.sentThreadID = threadID
	provider.sentRaw = append([]byte(nil), raw...)
	return provider.sendResult, provider.sendErr
}

func (*fakeMailProvider) GetAttachment(context.Context, string, string, string) ([]byte, error) {
	return nil, nil
}

func TestGmailSyncerStoresFullAndPartialChanges(t *testing.T) {
	fixture := newPostgresFixture(t)
	if _, err := fixture.store.pool.Exec(t.Context(), "UPDATE mail_accounts SET encrypted_credentials = $2 WHERE id = $1", fixture.accountID, []byte{1}); err != nil {
		t.Fatal(err)
	}
	plain := "A synchronized message"
	provider := &fakeMailProvider{
		profile: ProviderProfile{Address: "owner@example.com", HistoryID: "100"},
		list:    []ProviderMessageRef{{ID: "sync-message-1", ThreadID: "sync-thread-1"}},
		messages: map[string]ProviderMessage{"sync-message-1": {
			ID: "sync-message-1", ThreadID: "sync-thread-1", HistoryID: "100", InternalDate: "1700000000000",
			LabelIDs: []string{"INBOX", "UNREAD", "IMPORTANT"}, Payload: ProviderPart{
				MimeType: "multipart/mixed", Headers: []ProviderHeader{
					{Name: "From", Value: "Taylor Example <taylor@example.net>"}, {Name: "To", Value: "owner@example.com"},
					{Name: "Subject", Value: "Status"}, {Name: "Message-ID", Value: "<sync-1@example.net>"},
				}, Parts: []ProviderPart{
					{MimeType: "text/plain", Body: ProviderPartBody{Data: base64.RawURLEncoding.EncodeToString([]byte(plain)), Size: int64(len(plain))}},
					{MimeType: "application/pdf", Filename: "status.pdf", Body: ProviderPartBody{AttachmentID: "attachment-1", Size: 125}},
				},
			},
		}},
		history: map[string]ProviderHistoryPage{},
	}
	notifier := &recordingPushNotifier{}
	syncer := NewGmailSyncer(fixture.store.pool, provider, fixture.store, slog.New(slog.NewTextHandler(io.Discard, nil)), notifier, 20)
	if err := syncer.SyncAccount(t.Context(), fixture.accountID); err != nil {
		t.Fatal(err)
	}
	var conversationID, readState, textBody, cursor string
	var attachmentCount int
	if err := fixture.store.pool.QueryRow(t.Context(), `SELECT c.id::text, m.read_state, m.text_body,
		COALESCE(s.cursor, ''), (SELECT count(*) FROM attachments a WHERE a.message_id = m.id)
		FROM messages m JOIN threads t ON t.id = m.thread_id JOIN conversations c ON c.id = t.conversation_id
		LEFT JOIN provider_sync_states s ON s.mail_account_id = m.mail_account_id
		WHERE m.mail_account_id = $1 AND m.provider_message_id = 'sync-message-1'`, fixture.accountID).Scan(
		&conversationID, &readState, &textBody, &cursor, &attachmentCount); err != nil {
		t.Fatal(err)
	}
	if readState != "unread" || textBody != plain || cursor != "100" || attachmentCount != 1 {
		t.Fatalf("stored message state is read=%q body=%q cursor=%q attachments=%d", readState, textBody, cursor, attachmentCount)
	}
	var participantKey string
	if err := fixture.store.pool.QueryRow(t.Context(), "SELECT participant_key FROM conversations WHERE id = $1", conversationID).Scan(&participantKey); err != nil {
		t.Fatal(err)
	}
	if participantKey != "taylor@example.net" {
		t.Fatalf("participant key is %q", participantKey)
	}
	var folders []string
	if err := fixture.store.pool.QueryRow(t.Context(), `SELECT COALESCE(array_agg(f.slug ORDER BY f.slug), '{}')
		FROM folder_conversations fc JOIN folders f ON f.id = fc.folder_id WHERE fc.conversation_id = $1`, conversationID).Scan(&folders); err != nil {
		t.Fatal(err)
	}
	if !containsString(folders, "important") || !containsString(folders, "people") {
		t.Fatalf("automatic folders are %#v", folders)
	}
	message := provider.messages["sync-message-1"]
	message.LabelIDs = []string{"INBOX", "IMPORTANT"}
	provider.messages["sync-message-1"] = message
	provider.history["100"] = ProviderHistoryPage{ChangedIDs: []string{"sync-message-1"}, HistoryID: "101"}
	if err := syncer.SyncAccount(t.Context(), fixture.accountID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.pool.QueryRow(t.Context(), `SELECT read_state FROM messages
		WHERE mail_account_id = $1 AND provider_message_id = 'sync-message-1'`, fixture.accountID).Scan(&readState); err != nil {
		t.Fatal(err)
	}
	if readState != "read" {
		t.Fatalf("partial sync read state is %q", readState)
	}
	if len(notifier.notifications) != 0 {
		t.Fatalf("full sync or label update created notifications: %#v", notifier.notifications)
	}
	second := provider.messages["sync-message-1"]
	second.ID = "sync-message-2"
	second.ThreadID = "sync-thread-2"
	second.LabelIDs = []string{"INBOX", "UNREAD"}
	second.Payload.Headers = []ProviderHeader{
		{Name: "From", Value: "Morgan Example <morgan@example.net>"}, {Name: "To", Value: "owner@example.com"},
		{Name: "Subject", Value: "A new update"}, {Name: "Message-ID", Value: "<sync-2@example.net>"},
	}
	provider.messages[second.ID] = second
	provider.history["101"] = ProviderHistoryPage{ChangedIDs: []string{second.ID}, HistoryID: "102"}
	if err := syncer.SyncAccount(t.Context(), fixture.accountID); err != nil {
		t.Fatal(err)
	}
	if len(notifier.notifications) != 1 || notifier.notifications[0].Title != "Morgan Example" || notifier.notifications[0].Subject != "A new update" {
		t.Fatalf("new mail notifications are %#v", notifier.notifications)
	}
	provider.history["102"] = ProviderHistoryPage{DeletedIDs: []string{"sync-message-1"}, HistoryID: "103"}
	if err := syncer.SyncAccount(t.Context(), fixture.accountID); err != nil {
		t.Fatal(err)
	}
	var deleted bool
	if err := fixture.store.pool.QueryRow(t.Context(), `SELECT deleted_at IS NOT NULL FROM messages
		WHERE mail_account_id = $1 AND provider_message_id = 'sync-message-1'`, fixture.accountID).Scan(&deleted); err != nil {
		t.Fatal(err)
	}
	if !deleted {
		t.Fatal("partial sync did not delete the message")
	}
}
