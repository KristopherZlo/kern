package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type providerModification struct {
	accountID string
	messages  []string
	add       []string
	remove    []string
}

type recordingProvider struct {
	fakeMailProvider
	modifications  []providerModification
	attachmentData []byte
	attachmentCall []string
	originalData   []byte
	originalCall   []string
}

func (provider *recordingProvider) ModifyMessages(_ context.Context, accountID string, messages, add, remove []string) error {
	provider.modifications = append(provider.modifications, providerModification{accountID: accountID,
		messages: append([]string(nil), messages...), add: append([]string(nil), add...), remove: append([]string(nil), remove...)})
	return nil
}

func (provider *recordingProvider) GetAttachment(_ context.Context, accountID, messageID, attachmentID string) ([]byte, error) {
	provider.attachmentCall = []string{accountID, messageID, attachmentID}
	return append([]byte(nil), provider.attachmentData...), nil
}

func (provider *recordingProvider) GetOriginal(_ context.Context, accountID, messageID string) ([]byte, error) {
	provider.originalCall = []string{accountID, messageID}
	return append([]byte(nil), provider.originalData...), nil
}

func TestProviderActionsUpdateGmailLabels(t *testing.T) {
	fixture := newPostgresFixture(t)
	provider := &recordingProvider{}
	actions := NewProviderActions(fixture.store.pool, provider)
	var secondMessageID string
	if err := fixture.store.pool.QueryRow(t.Context(), "SELECT id::text FROM messages WHERE mail_account_id = $1 AND provider_message_id = 'provider-message-2'", fixture.accountID).Scan(&secondMessageID); err != nil {
		t.Fatal(err)
	}
	if err := actions.SetReadStates(t.Context(), fixture.userID, []string{fixture.firstMessageID, secondMessageID}, "read"); err != nil {
		t.Fatal(err)
	}
	archived := true
	if err := actions.PatchConversation(t.Context(), fixture.userID, fixture.conversationID, ConversationPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	spam := true
	if err := actions.PatchConversation(t.Context(), fixture.userID, fixture.conversationID, ConversationPatch{Spam: &spam}); err != nil {
		t.Fatal(err)
	}
	if len(provider.modifications) != 3 {
		t.Fatalf("provider modifications are %#v", provider.modifications)
	}
	if len(provider.modifications[0].messages) != 2 || !containsString(provider.modifications[0].remove, "UNREAD") ||
		!containsString(provider.modifications[1].remove, "INBOX") ||
		!containsString(provider.modifications[2].add, "SPAM") || !containsString(provider.modifications[2].remove, "INBOX") {
		t.Fatalf("provider modifications are %#v", provider.modifications)
	}
}

func TestProviderActionsDownloadOwnedAttachment(t *testing.T) {
	fixture := newPostgresFixture(t)
	provider := &recordingProvider{attachmentData: []byte("test attachment")}
	actions := NewProviderActions(fixture.store.pool, provider)
	var attachmentID string
	if err := fixture.store.pool.QueryRow(t.Context(), `INSERT INTO attachments (
		message_id, provider_attachment_id, file_name, content_type, byte_size
	) VALUES ($1, 'provider-attachment-1', 'report.txt', 'text/plain; charset=utf-8', $2) RETURNING id::text`,
		fixture.firstMessageID, len(provider.attachmentData)).Scan(&attachmentID); err != nil {
		t.Fatal(err)
	}
	attachment, err := actions.GetAttachment(t.Context(), fixture.userID, attachmentID)
	if err != nil || string(attachment.Data) != "test attachment" || attachment.Name != "report.txt" ||
		strings.Join(provider.attachmentCall, ",") != fixture.accountID+",provider-message-1,provider-attachment-1" {
		t.Fatalf("attachment is %#v, call is %#v, error is %v", attachment, provider.attachmentCall, err)
	}
	if _, err := actions.GetAttachment(t.Context(), developmentUserID, attachmentID); err != errNotFound {
		t.Fatalf("cross-user error is %v", err)
	}

	sessions := NewPostgresSessionManager(fixture.store.pool)
	credentials, err := sessions.Create(t.Context(), fixture.userID, "Attachment browser")
	if err != nil {
		t.Fatal(err)
	}
	handler := NewAPI(fixture.store, sessions, nil, APIOptions{ProviderActions: actions}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	request := httptest.NewRequest(http.MethodGet, "/api/v1/attachments/"+attachmentID, nil)
	authenticateTestRequest(request, credentials, false)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Body.String() != "test attachment" ||
		response.Header().Get("Content-Disposition") != `attachment; filename=report.txt` || response.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("status is %d, headers are %#v, body is %q", response.Code, response.Header(), response.Body.String())
	}
}

func TestProviderActionsLoadOwnedOriginal(t *testing.T) {
	fixture := newPostgresFixture(t)
	provider := &recordingProvider{originalData: []byte("From: Alex <alex@example.com>\r\n\r\nBody")}
	actions := NewProviderActions(fixture.store.pool, provider)

	source, err := actions.GetOriginal(t.Context(), fixture.userID, fixture.firstMessageID)
	if err != nil || string(source) != string(provider.originalData) ||
		strings.Join(provider.originalCall, ",") != fixture.accountID+",provider-message-1" {
		t.Fatalf("source is %q, call is %#v, error is %v", source, provider.originalCall, err)
	}
	if _, err := actions.GetOriginal(t.Context(), developmentUserID, fixture.firstMessageID); err != errNotFound {
		t.Fatalf("cross-user error is %v", err)
	}

	sessions := NewPostgresSessionManager(fixture.store.pool)
	credentials, err := sessions.Create(t.Context(), fixture.userID, "Original browser")
	if err != nil {
		t.Fatal(err)
	}
	handler := NewAPI(fixture.store, sessions, nil, APIOptions{ProviderActions: actions}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	request := httptest.NewRequest(http.MethodGet, "/api/v1/messages/"+fixture.firstMessageID+"/original", nil)
	authenticateTestRequest(request, credentials, false)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "private, no-store" ||
		!strings.Contains(response.Body.String(), `"source":"From: Alex`) {
		t.Fatalf("status is %d, headers are %#v, body is %q", response.Code, response.Header(), response.Body.String())
	}
}

func TestProviderActionsDownloadTemporaryOutgoingAttachment(t *testing.T) {
	fixture := newPostgresFixture(t)
	provider := &recordingProvider{}
	actions := NewProviderActions(fixture.store.pool, provider)
	upload, err := fixture.store.CreateAttachmentUpload(t.Context(), fixture.userID, "draft.txt", "text/plain", []byte("draft attachment"), false)
	if err != nil {
		t.Fatal(err)
	}
	queued, err := fixture.store.CreateOutgoing(t.Context(), fixture.userID, OutgoingMessage{
		ConversationID: fixture.conversationID, ThreadID: fixture.threadID, AccountID: fixture.accountID,
		Recipients: []Recipient{{Address: "alex@example.com"}}, Subject: "Project status", Body: "Draft body",
		AttachmentIDs: []string{upload.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(queued.Message.Attachments) != 1 {
		t.Fatalf("queued attachments are %#v", queued.Message.Attachments)
	}
	download, err := actions.GetAttachment(t.Context(), fixture.userID, queued.Message.Attachments[0].ID)
	if err != nil || download.Name != "draft.txt" || string(download.Data) != "draft attachment" || len(provider.attachmentCall) != 0 {
		t.Fatalf("download is %#v, provider call is %#v, error is %v", download, provider.attachmentCall, err)
	}
}

func TestProviderActionsPreviewInlineUpload(t *testing.T) {
	fixture := newPostgresFixture(t)
	actions := NewProviderActions(fixture.store.pool, &recordingProvider{})
	upload, err := fixture.store.CreateAttachmentUpload(t.Context(), fixture.userID, "diagram.png", "image/png", []byte("image"), true)
	if err != nil {
		t.Fatal(err)
	}
	download, err := actions.GetAttachment(t.Context(), fixture.userID, upload.ID)
	if err != nil || !download.Inline || download.Name != "diagram.png" || string(download.Data) != "image" {
		t.Fatalf("download is %#v, error is %v", download, err)
	}
	if _, err := actions.GetAttachment(t.Context(), developmentUserID, upload.ID); err != errNotFound {
		t.Fatalf("cross-user error is %v", err)
	}
}
