package main

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"testing"
	"time"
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
	attachments   map[string][]byte
	messageCalls  map[string]int
	listTokens    []string
	syncCursor    string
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

func (provider *fakeMailProvider) ListMessages(_ context.Context, _, token string, limit int) (ProviderMessagePage, error) {
	provider.listTokens = append(provider.listTokens, token)
	start, _ := strconv.Atoi(token)
	end := min(start+limit, len(provider.list))
	page := ProviderMessagePage{Messages: provider.list[start:end]}
	if end < len(provider.list) {
		page.NextPageToken = strconv.Itoa(end)
	} else {
		page.SyncCursor = provider.syncCursor
	}
	return page, nil
}

func TestMailSyncerStoresProviderCursorAfterInitialDelta(t *testing.T) {
	fixture := newPostgresFixture(t)
	if _, err := fixture.store.pool.Exec(t.Context(), `UPDATE mail_accounts SET provider = 'microsoft',
		encrypted_credentials = $2 WHERE id = $1`, fixture.accountID, []byte{1}); err != nil {
		t.Fatal(err)
	}
	provider := &fakeMailProvider{
		profile:  ProviderProfile{Address: "owner@example.com", HistoryID: microsoftInitialCursor},
		list:     []ProviderMessageRef{{ID: "provider-message-1", ThreadID: "provider-thread-1"}},
		messages: make(map[string]ProviderMessage), history: make(map[string]ProviderHistoryPage), syncCursor: "graph-delta-cursor",
	}
	syncer := NewMailSyncer(fixture.store.pool, provider, "microsoft", fixture.store, testLogger(), nil, 20)
	if err := syncer.SyncAccount(t.Context(), fixture.accountID); err != nil {
		t.Fatal(err)
	}
	var cursor string
	if err := fixture.store.pool.QueryRow(t.Context(), `SELECT cursor FROM provider_sync_states WHERE mail_account_id = $1`, fixture.accountID).Scan(&cursor); err != nil {
		t.Fatal(err)
	}
	if cursor != "graph-delta-cursor" {
		t.Fatalf("stored provider cursor is %q", cursor)
	}
}

func (provider *fakeMailProvider) GetMessage(_ context.Context, _, messageID string) (ProviderMessage, error) {
	if provider.messageCalls == nil {
		provider.messageCalls = make(map[string]int)
	}
	provider.messageCalls[messageID]++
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

func (provider *fakeMailProvider) GetAttachment(_ context.Context, _, _, attachmentID string) ([]byte, error) {
	data, ok := provider.attachments[attachmentID]
	if !ok {
		return nil, errors.New("missing fake attachment")
	}
	return append([]byte(nil), data...), nil
}

func TestMailSyncerStoresFullAndPartialChanges(t *testing.T) {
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
					{MimeType: "text/plain", Body: ProviderPartBody{AttachmentID: "body-1", Size: int64(len(plain))}},
					{MimeType: "application/pdf", Filename: "status.pdf", Body: ProviderPartBody{AttachmentID: "attachment-1", Size: 125}},
				},
			},
		}},
		history: map[string]ProviderHistoryPage{}, attachments: map[string][]byte{"body-1": []byte(plain)},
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
	conversation, err := fixture.store.Conversation(t.Context(), fixture.userID, conversationID)
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(conversation.Folders, "important") || !containsString(conversation.Folders, "people") {
		t.Fatalf("automatic folders are %#v", conversation.Folders)
	}
	message := provider.messages["sync-message-1"]
	var attachmentBefore, attachmentAfter string
	if err := fixture.store.pool.QueryRow(t.Context(), `SELECT a.id::text FROM attachments a JOIN messages m ON m.id = a.message_id
		WHERE m.mail_account_id = $1 AND m.provider_message_id = 'sync-message-1'`, fixture.accountID).Scan(&attachmentBefore); err != nil {
		t.Fatal(err)
	}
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
	if err := fixture.store.pool.QueryRow(t.Context(), `SELECT a.id::text FROM attachments a JOIN messages m ON m.id = a.message_id
		WHERE m.mail_account_id = $1 AND m.provider_message_id = 'sync-message-1'`, fixture.accountID).Scan(&attachmentAfter); err != nil || attachmentAfter != attachmentBefore {
		t.Fatal("label synchronization changed the attachment download address")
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

func TestGmailBackfillRestartsLegacyProgressWithoutDownloadingStoredMessages(t *testing.T) {
	fixture := newPostgresFixture(t)
	ctx := t.Context()
	if _, err := fixture.store.pool.Exec(ctx, "UPDATE mail_accounts SET encrypted_credentials = $2 WHERE id = $1", fixture.accountID, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.pool.Exec(ctx, `INSERT INTO provider_sync_states (
		mail_account_id, cursor, backfill_page_token, history_complete
	) VALUES ($1, '100', '12340', false)`, fixture.accountID); err != nil {
		t.Fatal(err)
	}
	provider := &fakeMailProvider{
		list:     []ProviderMessageRef{{ID: "provider-message-1", ThreadID: "provider-thread-1"}},
		messages: make(map[string]ProviderMessage), history: make(map[string]ProviderHistoryPage),
	}
	syncer := NewGmailSyncer(fixture.store.pool, provider, fixture.store, testLogger(), nil, 100)
	if err := syncer.SyncAccount(ctx, fixture.accountID); err != nil {
		t.Fatal(err)
	}
	if len(provider.listTokens) != 1 || provider.listTokens[0] != "" {
		t.Fatalf("legacy import resumed with page tokens %#v", provider.listTokens)
	}
	if provider.messageCalls["provider-message-1"] != 0 {
		t.Fatal("stored message was downloaded during the restarted presence scan")
	}
}

func TestMailSyncerReconcilesUnknownOutgoingByMessageID(t *testing.T) {
	fixture := newPostgresFixture(t)
	ctx := t.Context()
	initial, err := fixture.store.SaveDraft(ctx, fixture.userID, fixture.conversationID, Draft{
		AccountID: fixture.accountID, ThreadID: fixture.threadID, Recipients: []Recipient{{Address: "alex@example.com"}},
		Subject: "Project status", Body: "Sent body",
	})
	if err != nil {
		t.Fatal(err)
	}
	queued, err := fixture.store.CreateOutgoing(ctx, fixture.userID, OutgoingMessage{
		SubmissionID: "submission-reconcile-send", DraftRevision: initial.Revision,
		ConversationID: fixture.conversationID, ThreadID: fixture.threadID, AccountID: fixture.accountID,
		Recipients: []Recipient{{Address: "alex@example.com"}}, Subject: "Project status", Body: "Sent body",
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
		Subject: "Project status", Body: "Newer draft", Revision: conversation.DraftRevision,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.pool.Exec(ctx, `UPDATE messages SET message_id_header = '<kern-reconcile@example.com>', delivery_state = 'unknown'
		WHERE id = $1`, queued.Message.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.pool.Exec(ctx, `UPDATE outbox SET state = 'failed', last_error_code = 'delivery_unknown' WHERE id = $1`, queued.OutboxID); err != nil {
		t.Fatal(err)
	}
	syncer := NewGmailSyncer(fixture.store.pool, &fakeMailProvider{}, fixture.store, testLogger(), nil, 20)
	conversationID, err := syncer.saveMessage(ctx, fixture.userID, fixture.accountID, "owner@example.com", ParsedMessage{
		ProviderID: "gmail-reconciled", ProviderThreadID: "provider-thread-1", MessageID: "<kern-reconcile@example.com>",
		SenderAddress: "owner@example.com", Recipients: []string{"alex@example.com"}, Subject: "Project status", Text: "Sent body",
		SentAt: time.Now().UTC(), ReceivedAt: time.Now().UTC(), Labels: []string{"SENT"},
	})
	if err != nil || conversationID != fixture.conversationID {
		t.Fatalf("reconciled conversation is %q, error is %v", conversationID, err)
	}
	var outboxState, delivery, providerID, draftBody string
	if err := fixture.store.pool.QueryRow(ctx, `SELECT o.state, m.delivery_state, m.provider_message_id,
		(SELECT text_body FROM drafts WHERE user_id = $3 AND conversation_id = $4)
		FROM outbox o JOIN messages m ON m.id = o.message_id WHERE o.id = $1 AND m.id = $2`,
		queued.OutboxID, queued.Message.ID, fixture.userID, fixture.conversationID).Scan(&outboxState, &delivery, &providerID, &draftBody); err != nil {
		t.Fatal(err)
	}
	if outboxState != "sent" || delivery != "sent" || providerID != "gmail-reconciled" || draftBody != "Newer draft" {
		t.Fatalf("reconciled state is outbox=%q delivery=%q provider=%q draft=%q", outboxState, delivery, providerID, draftBody)
	}
	var messageCount int
	if err := fixture.store.pool.QueryRow(ctx, `SELECT count(*) FROM messages WHERE id = $1 OR
		(mail_account_id = $2 AND provider_message_id = 'gmail-reconciled')`, queued.Message.ID, fixture.accountID).Scan(&messageCount); err != nil || messageCount != 1 {
		t.Fatalf("reconciled message count is %d, error is %v", messageCount, err)
	}
}

func TestGmailFullSyncReconcilesRemoteDeletionsOnlyAfterLastPage(t *testing.T) {
	fixture := newPostgresFixture(t)
	ctx := t.Context()
	if _, err := fixture.store.pool.Exec(ctx, `UPDATE mail_accounts SET encrypted_credentials = $2 WHERE id = $1`, fixture.accountID, []byte{1}); err != nil {
		t.Fatal(err)
	}
	providerMessage := func(id, messageID string) ProviderMessage {
		body := []byte("Current Gmail body")
		return ProviderMessage{ID: id, ThreadID: "provider-thread-1", InternalDate: "1700000000000", LabelIDs: []string{"INBOX"},
			Payload: ProviderPart{MimeType: "text/plain", Headers: []ProviderHeader{
				{Name: "From", Value: "Alex Example <alex@example.com>"}, {Name: "To", Value: "owner@example.com"},
				{Name: "Subject", Value: "Project status"}, {Name: "Message-ID", Value: messageID},
			}, Body: ProviderPartBody{Data: base64.RawURLEncoding.EncodeToString(body), Size: int64(len(body))}}}
	}
	provider := &fakeMailProvider{
		profile: ProviderProfile{Address: "owner@example.com", HistoryID: "200"},
		list: []ProviderMessageRef{{ID: "provider-message-1", ThreadID: "provider-thread-1"},
			{ID: "provider-message-new", ThreadID: "provider-thread-1"}},
		messages: map[string]ProviderMessage{
			"provider-message-1":   providerMessage("provider-message-1", "<current-1@example.com>"),
			"provider-message-new": providerMessage("provider-message-new", "<current-2@example.com>"),
		},
		history: map[string]ProviderHistoryPage{},
	}
	syncer := NewGmailSyncer(fixture.store.pool, provider, fixture.store, testLogger(), nil, 1)
	if err := syncer.SyncAccount(ctx, fixture.accountID); err != nil {
		t.Fatal(err)
	}
	var deleted bool
	if err := fixture.store.pool.QueryRow(ctx, `SELECT deleted_at IS NOT NULL FROM messages
		WHERE mail_account_id = $1 AND provider_message_id = 'provider-message-2'`, fixture.accountID).Scan(&deleted); err != nil || deleted {
		t.Fatalf("message was deleted before the last page: deleted=%v error=%v", deleted, err)
	}
	if err := syncer.SyncAccount(ctx, fixture.accountID); err != nil {
		t.Fatal(err)
	}
	var generation *string
	if err := fixture.store.pool.QueryRow(ctx, `SELECT deleted_at IS NOT NULL,
		(SELECT full_sync_generation::text FROM provider_sync_states WHERE mail_account_id = $1)
		FROM messages WHERE mail_account_id = $1 AND provider_message_id = 'provider-message-2'`, fixture.accountID).Scan(&deleted, &generation); err != nil {
		t.Fatal(err)
	}
	if !deleted || generation != nil {
		t.Fatalf("completed reconciliation is deleted=%v generation=%v", deleted, generation)
	}
	var current int
	if err := fixture.store.pool.QueryRow(ctx, `SELECT count(*) FROM messages WHERE mail_account_id = $1
		AND provider_message_id IN ('provider-message-1', 'provider-message-new') AND deleted_at IS NULL`, fixture.accountID).Scan(&current); err != nil || current != 2 {
		t.Fatalf("current Gmail message count is %d, error is %v", current, err)
	}
}

func TestGmailHistoryImportResumesAfterFailureAndRestart(t *testing.T) {
	fixture := newPostgresFixture(t)
	ctx := t.Context()
	if _, err := fixture.store.pool.Exec(ctx, "UPDATE mail_accounts SET encrypted_credentials = $2 WHERE id = $1", fixture.accountID, []byte{1}); err != nil {
		t.Fatal(err)
	}
	provider := &fakeMailProvider{
		profile:  ProviderProfile{Address: "owner@example.com", HistoryID: "100"},
		messages: make(map[string]ProviderMessage), history: make(map[string]ProviderHistoryPage),
	}
	message := func(id string) ProviderMessage {
		return ProviderMessage{ID: id, ThreadID: id, InternalDate: "1700000000000", LabelIDs: []string{"INBOX", "UNREAD"},
			Payload: ProviderPart{MimeType: "text/plain", Headers: []ProviderHeader{
				{Name: "From", Value: "sender@example.net"}, {Name: "To", Value: "owner@example.com"}, {Name: "Subject", Value: "History"},
			}, Body: ProviderPartBody{Data: base64.RawURLEncoding.EncodeToString([]byte("Imported mail"))}}}
	}
	for i := 1; i <= 4; i++ {
		id := "backfill-" + strconv.Itoa(i)
		provider.list = append(provider.list, ProviderMessageRef{ID: id, ThreadID: id})
		provider.messages[id] = message(id)
	}
	notifier := &recordingPushNotifier{}
	worker := func() *MailSyncer {
		return NewGmailSyncer(fixture.store.pool, provider, fixture.store, testLogger(), notifier, 2)
	}
	check := func(wantCount int, wantToken string, wantComplete bool) {
		t.Helper()
		var count int
		var token string
		var complete bool
		if err := fixture.store.pool.QueryRow(ctx, `SELECT backfill_page_token, history_complete,
			(SELECT count(*) FROM messages WHERE mail_account_id = $1 AND provider_message_id LIKE 'backfill-%')
			FROM provider_sync_states WHERE mail_account_id = $1`, fixture.accountID).Scan(&token, &complete, &count); err != nil {
			t.Fatal(err)
		}
		if count != wantCount || token != wantToken || complete != wantComplete {
			t.Fatalf("import progress: count=%d token=%q complete=%v", count, token, complete)
		}
	}
	if err := worker().SyncAccount(ctx, fixture.accountID); err != nil {
		t.Fatal(err)
	}
	check(2, "2", false)
	provider.messages["live"] = message("live")
	provider.history["100"] = ProviderHistoryPage{ChangedIDs: []string{"live"}, HistoryID: "101"}
	delete(provider.messages, "backfill-4")
	if err := worker().SyncAccount(ctx, fixture.accountID); err == nil {
		t.Fatal("expected the incomplete page to fail")
	}
	check(3, "2", false)
	if len(notifier.notifications) != 1 {
		t.Fatal("live mail must notify; historical mail must not")
	}
	provider.messages["backfill-4"] = message("backfill-4")
	if err := worker().SyncAccount(ctx, fixture.accountID); err != nil {
		t.Fatal(err)
	}
	check(4, "", true)
	if provider.messageCalls["backfill-3"] != 1 {
		t.Fatalf("stored message was fetched %d times after a page retry", provider.messageCalls["backfill-3"])
	}
	accounts, err := fixture.store.Accounts(ctx, fixture.userID)
	if err != nil || !accounts[0].HistoryComplete {
		t.Fatal("completed import is not visible in account status")
	}
	if len(notifier.notifications) != 1 {
		t.Fatal("replayed history generated a notification")
	}
}
