package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMicrosoftProviderUsesFolderDeltaAndDeferredSendIdentity(t *testing.T) {
	fixture := newPostgresFixture(t)
	cipher, err := NewCredentialCipher(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{6}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := cipher.Encrypt(GoogleCredentials{AccessToken: "graph-access", RefreshToken: "graph-refresh",
		TokenType: "Bearer", Scope: microsoftScopes, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.pool.Exec(t.Context(), `UPDATE mail_accounts SET provider = 'microsoft',
		address = 'outlook@example.com', encrypted_credentials = $2 WHERE id = $1`, fixture.accountID, encrypted); err != nil {
		t.Fatal(err)
	}
	var serverURL string
	var sentMIME []byte
	var batchRequests []struct {
		Method string         `json:"method"`
		URL    string         `json:"url"`
		Body   map[string]any `json:"body"`
	}
	graph := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer graph-access" || !strings.Contains(request.Header.Get("Prefer"), "ImmutableId") {
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/me/mailFolders":
			_, _ = writer.Write([]byte(`{"value":[{"id":"folder-inbox","childFolderCount":0}]}`))
		case "/me/mailFolders/folder-inbox/messages/delta":
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"value":            []map[string]string{{"id": "message-1", "conversationId": "conversation-1"}},
				"@odata.deltaLink": serverURL + "/delta/inbox-1",
			})
		case "/delta/inbox-1":
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"value":            []map[string]any{{"id": "message-1", "@removed": map[string]string{"reason": "changed"}}},
				"@odata.deltaLink": serverURL + "/delta/inbox-2",
			})
		case "/me/messages/message-1":
			if strings.Contains(request.URL.Query().Get("$expand"), "contentBytes") {
				t.Error("message request included attachment bytes")
			}
			_, _ = writer.Write([]byte(`{
				"id":"message-1","conversationId":"conversation-1","internetMessageId":"<message-1@example.com>",
				"subject":"Graph message","body":{"contentType":"html","content":"<p>Hello <strong>Graph</strong></p><script>bad()</script>"},
				"from":{"emailAddress":{"name":"Alex","address":"alex@example.com"}},
				"toRecipients":[{"emailAddress":{"name":"Owner","address":"outlook@example.com"}}],
				"receivedDateTime":"2026-09-30T10:00:00Z","sentDateTime":"2026-09-30T09:59:00Z","isRead":false,
				"parentFolderId":"folder-inbox","internetMessageHeaders":[{"name":"X-Auto-Response-Suppress","value":"None"}],
				"attachments":[{"@odata.type":"#microsoft.graph.fileAttachment","id":"attachment-1","name":"report.txt","contentType":"text/plain","size":12,"isInline":false}]
			}`))
		case "/me/mailFolders/inbox":
			_, _ = writer.Write([]byte(`{"id":"folder-inbox"}`))
		case "/me/mailFolders/junkemail":
			_, _ = writer.Write([]byte(`{"id":"folder-junk"}`))
		case "/me/mailFolders/deleteditems":
			_, _ = writer.Write([]byte(`{"id":"folder-trash"}`))
		case "/me/mailFolders/sentitems":
			_, _ = writer.Write([]byte(`{"id":"folder-sent"}`))
		case "/me/messages/message-1/attachments/attachment-1":
			_, _ = writer.Write([]byte(`{"contentBytes":"YXR0YWNobWVudA==","size":10}`))
		case "/$batch":
			var payload struct {
				Requests []struct {
					Method string         `json:"method"`
					URL    string         `json:"url"`
					Body   map[string]any `json:"body"`
				} `json:"requests"`
			}
			if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
				t.Error(err)
				writer.WriteHeader(http.StatusBadRequest)
				return
			}
			batchRequests = append(batchRequests, payload.Requests...)
			responses := make([]map[string]any, len(payload.Requests))
			for index := range payload.Requests {
				responses[index] = map[string]any{"id": index, "status": http.StatusOK}
			}
			_ = json.NewEncoder(writer).Encode(map[string]any{"responses": responses})
		case "/me/sendMail":
			if request.Header.Get("Content-Type") != "text/plain" {
				t.Errorf("send content type is %q", request.Header.Get("Content-Type"))
			}
			encoded, _ := io.ReadAll(request.Body)
			sentMIME, err = base64.StdEncoding.DecodeString(string(encoded))
			if err != nil {
				t.Error(err)
			}
			writer.WriteHeader(http.StatusAccepted)
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer graph.Close()
	serverURL = graph.URL
	provider, err := NewMicrosoftProvider(fixture.store.pool, cipher, MicrosoftProviderConfig{
		ClientID: "client-id", ClientSecret: "client-secret", BaseURL: graph.URL, TokenURL: graph.URL + "/token",
	})
	if err != nil {
		t.Fatal(err)
	}
	page, err := provider.ListMessages(t.Context(), fixture.accountID, "", 100)
	if err != nil || len(page.Messages) != 1 || page.Messages[0].ID != "message-1" || page.NextPageToken != "" || page.SyncCursor == "" {
		t.Fatalf("initial delta page is %#v, error is %v", page, err)
	}
	message, err := provider.GetMessage(t.Context(), fixture.accountID, "message-1")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseProviderMessage(message)
	if err != nil || parsed.SenderAddress != "alex@example.com" || !containsString(parsed.Labels, "INBOX") ||
		!containsString(parsed.Labels, "UNREAD") || !strings.Contains(parsed.HTML, "<strong>Graph</strong>") ||
		strings.Contains(parsed.HTML, "script") || len(parsed.Attachments) != 1 || parsed.Attachments[0].ProviderID != "attachment-1" {
		t.Fatalf("parsed Microsoft message is %#v, error is %v", parsed, err)
	}
	attachment, err := provider.GetAttachment(t.Context(), fixture.accountID, "message-1", "attachment-1")
	if err != nil || string(attachment) != "attachment" {
		t.Fatalf("attachment is %q, error is %v", attachment, err)
	}
	if err := provider.ModifyMessages(t.Context(), fixture.accountID, []string{"message-1"}, []string{"TRASH"}, []string{"UNREAD", "INBOX"}); err != nil {
		t.Fatal(err)
	}
	if len(batchRequests) != 2 || batchRequests[0].Method != http.MethodPatch || batchRequests[0].Body["isRead"] != true ||
		batchRequests[1].Method != http.MethodPost || batchRequests[1].URL != "/me/messages/message-1/move" ||
		batchRequests[1].Body["destinationId"] != "folder-trash" {
		t.Fatalf("Microsoft batch requests are %#v", batchRequests)
	}
	history, err := provider.ListHistory(t.Context(), fixture.accountID, page.SyncCursor, "")
	if err != nil || len(history.ChangedIDs) != 1 || history.ChangedIDs[0] != "message-1" || len(history.DeletedIDs) != 0 || history.HistoryID == "" {
		t.Fatalf("Microsoft history page is %#v, error is %v", history, err)
	}
	sent, err := provider.SendMessage(t.Context(), fixture.accountID, "", []byte("Subject: Test\r\n\r\nBody"))
	if err != nil || !sent.DeferredIdentity || !strings.Contains(string(sentMIME), "Subject: Test") {
		t.Fatalf("Microsoft send result is %#v, MIME is %q, error is %v", sent, sentMIME, err)
	}
}
