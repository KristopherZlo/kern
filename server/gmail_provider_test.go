package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestGmailProviderUsesTheRESTContract(t *testing.T) {
	fixture := newPostgresFixture(t)
	cipher, err := NewCredentialCipher(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{4}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := cipher.Encrypt(GoogleCredentials{
		AccessToken: "expired-token", RefreshToken: "refresh-token", TokenType: "Bearer",
		Scope: googleMailScope + " " + googleContactsScope, ExpiresAt: time.Now().Add(-time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.pool.Exec(t.Context(), "UPDATE mail_accounts SET encrypted_credentials = $2 WHERE id = $1", fixture.accountID, encrypted); err != nil {
		t.Fatal(err)
	}
	var providerURL string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/token":
			if err := request.ParseForm(); err != nil || request.Form.Get("refresh_token") != "refresh-token" ||
				request.Form.Get("client_id") != "client-id" || request.Form.Get("client_secret") != "client-secret" {
				t.Error("token refresh request is invalid")
				writer.WriteHeader(http.StatusBadRequest)
				return
			}
			writeTestJSON(writer, map[string]any{"access_token": "fresh-token", "token_type": "Bearer", "expires_in": 3600})
			return
		}
		if request.Header.Get("Authorization") != "Bearer fresh-token" {
			t.Errorf("authorization header is %q", request.Header.Get("Authorization"))
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch request.URL.Path {
		case "/gmail/v1/users/me/profile":
			writeTestJSON(writer, map[string]string{"emailAddress": "owner@example.com", "historyId": "100"})
		case "/people/v1/people/me/connections":
			if request.URL.Query().Get("personFields") != "emailAddresses,photos" {
				t.Error("contact field mask is invalid")
			}
			writeTestJSON(writer, map[string]any{"connections": []any{map[string]any{
				"emailAddresses": []any{map[string]string{"value": "alex@example.com"}},
				"photos":         []any{map[string]any{"url": "https://lh3.googleusercontent.com/alex", "default": false}},
			}}})
		case "/gmail/v1/users/me/messages":
			if request.URL.Query().Get("maxResults") != "25" || request.URL.Query().Get("includeSpamTrash") != "true" {
				t.Error("message page size is invalid")
			}
			writeTestJSON(writer, map[string]any{"messages": []map[string]string{{"id": "m1", "threadId": "t1"}}, "nextPageToken": "next"})
		case "/gmail/v1/users/me/messages/m1":
			if request.URL.Query().Get("format") == "RAW" {
				writeTestJSON(writer, map[string]string{"raw": base64.RawURLEncoding.EncodeToString([]byte("From: Alex <alex@example.com>\r\nSubject: Test\r\n\r\nBody"))})
				return
			}
			if request.URL.Query().Get("format") != "FULL" {
				t.Error("message format is invalid")
			}
			writeTestJSON(writer, map[string]any{"id": "m1", "threadId": "t1", "historyId": "101", "internalDate": "1700000000000",
				"labelIds": []string{"INBOX", "UNREAD"}, "payload": map[string]any{"mimeType": "text/plain"}})
		case "/gmail/v1/users/me/history":
			if request.URL.Query().Get("startHistoryId") == "expired" {
				writer.WriteHeader(http.StatusNotFound)
				return
			}
			if len(request.URL.Query()["historyTypes"]) != 4 {
				t.Error("history change types are incomplete")
			}
			writeTestJSON(writer, map[string]any{"historyId": "110", "history": []any{
				map[string]any{"messagesAdded": []any{map[string]any{"message": map[string]string{"id": "m2", "threadId": "t2"}}}},
				map[string]any{"labelsRemoved": []any{map[string]any{"message": map[string]string{"id": "m1", "threadId": "t1"}}}},
				map[string]any{"messagesDeleted": []any{map[string]any{"message": map[string]string{"id": "m3", "threadId": "t3"}}}},
			}})
		case "/gmail/v1/users/me/messages/m1/modify":
			var body map[string][]string
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil || len(body["ids"]) != 0 || len(body["removeLabelIds"]) != 1 {
				t.Error("modify request is invalid")
			}
			writeTestJSON(writer, map[string]string{"id": "m1"})
		case "/gmail/v1/users/me/messages/send":
			var body struct {
				Raw      string `json:"raw"`
				ThreadID string `json:"threadId"`
			}
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			raw, decodeErr := base64.RawURLEncoding.DecodeString(body.Raw)
			if string(raw) == "Subject: Unknown\r\n\r\nBody" {
				writer.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if decodeErr != nil || string(raw) != "Subject: Test\r\n\r\nBody" || body.ThreadID != "t1" {
				t.Error("send request is invalid")
			}
			writeTestJSON(writer, map[string]any{"id": "sent-1", "threadId": "t1", "labelIds": []string{"SENT"}})
		case "/gmail/v1/users/me/messages/m1/attachments/a1":
			writeTestJSON(writer, map[string]any{"data": base64.URLEncoding.EncodeToString([]byte("file")), "size": 4})
		case "/gmail/v1/users/me/messages/m1/attachments/limited":
			writer.Header().Set("Retry-After", "17")
			writer.WriteHeader(http.StatusForbidden)
			writeTestJSON(writer, map[string]any{"error": map[string]any{"errors": []map[string]string{{"reason": "userRateLimitExceeded"}}}})
		default:
			t.Errorf("unexpected provider URL %s%s", providerURL, request.URL.Path)
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	providerURL = server.URL
	provider, err := NewGmailProvider(fixture.store.pool, cipher, GmailConfig{
		ClientID: "client-id", ClientSecret: "client-secret", BaseURL: server.URL + "/gmail/v1", PeopleBaseURL: server.URL + "/people/v1", TokenURL: server.URL + "/token",
	})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := provider.Profile(t.Context(), fixture.accountID)
	if err != nil || profile.HistoryID != "100" {
		t.Fatalf("profile is %#v, error is %v", profile, err)
	}
	avatars, err := provider.ContactAvatars(t.Context(), fixture.accountID)
	if err != nil || avatars["alex@example.com"] != "https://lh3.googleusercontent.com/alex" {
		t.Fatalf("contact avatars are %#v, error is %v", avatars, err)
	}
	page, err := provider.ListMessages(t.Context(), fixture.accountID, "", 25)
	if err != nil || len(page.Messages) != 1 || page.NextPageToken != "next" {
		t.Fatalf("message page is %#v, error is %v", page, err)
	}
	message, err := provider.GetMessage(t.Context(), fixture.accountID, "m1")
	if err != nil || message.ID != "m1" || message.ReceivedAt().IsZero() {
		t.Fatalf("message is %#v, error is %v", message, err)
	}
	original, err := provider.GetOriginal(t.Context(), fixture.accountID, "m1")
	if err != nil || string(original) != "From: Alex <alex@example.com>\r\nSubject: Test\r\n\r\nBody" {
		t.Fatalf("original is %q, error is %v", original, err)
	}
	history, err := provider.ListHistory(t.Context(), fixture.accountID, "100", "")
	if err != nil || !containsString(history.ChangedIDs, "m1") || !containsString(history.ChangedIDs, "m2") || !containsString(history.DeletedIDs, "m3") {
		t.Fatalf("history is %#v, error is %v", history, err)
	}
	if _, err := provider.ListHistory(t.Context(), fixture.accountID, "expired", ""); err != errProviderCursor {
		t.Fatalf("expired cursor error is %v", err)
	}
	if err := provider.ModifyMessages(t.Context(), fixture.accountID, []string{"m1"}, nil, []string{"UNREAD"}); err != nil {
		t.Fatal(err)
	}
	sent, err := provider.SendMessage(t.Context(), fixture.accountID, "t1", []byte("Subject: Test\r\n\r\nBody"))
	if err != nil || sent.ID != "sent-1" {
		t.Fatalf("sent message is %#v, error is %v", sent, err)
	}
	if _, err := provider.SendMessage(t.Context(), fixture.accountID, "t1", []byte("Subject: Unknown\r\n\r\nBody")); !errors.Is(err, errProviderDeliveryUnknown) {
		t.Fatalf("ambiguous send error is %v", err)
	}
	attachment, err := provider.GetAttachment(t.Context(), fixture.accountID, "m1", "a1")
	if err != nil || string(attachment) != "file" {
		t.Fatalf("attachment is %q, error is %v", attachment, err)
	}
	if _, err := provider.GetAttachment(t.Context(), fixture.accountID, "m1", "limited"); !errors.Is(err, errProviderRateLimit) || providerRetryAfter(err) != 17*time.Second {
		t.Fatalf("quota failure must preserve its retry delay: %v", err)
	}
	var saved []byte
	if err := fixture.store.pool.QueryRow(t.Context(), "SELECT encrypted_credentials FROM mail_accounts WHERE id = $1", fixture.accountID).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	var credentials GoogleCredentials
	if err := cipher.Decrypt(saved, &credentials); err != nil || credentials.AccessToken != "fresh-token" || credentials.RefreshToken != "refresh-token" {
		t.Fatalf("credentials are %#v, error is %v", credentials, err)
	}
}

func TestGmailProviderRequiresHTTPS(t *testing.T) {
	fixture := newPostgresFixture(t)
	cipher, err := NewCredentialCipher(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{4}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewGmailProvider(fixture.store.pool, cipher, GmailConfig{
		ClientID: "client-id", ClientSecret: "client-secret", BaseURL: "http://mail.invalid", TokenURL: "https://token.invalid", RequireHTTPS: true,
	}); err == nil {
		t.Fatal("production Gmail provider accepted HTTP")
	}
}

func TestGmailProviderSerializesConcurrentTokenRefresh(t *testing.T) {
	fixture := newPostgresFixture(t)
	cipher, err := NewCredentialCipher(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{5}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := cipher.Encrypt(GoogleCredentials{AccessToken: "expired", RefreshToken: "refresh-token", TokenType: "Bearer",
		Scope: googleMailScope, ExpiresAt: time.Now().Add(-time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.pool.Exec(t.Context(), `UPDATE mail_accounts SET encrypted_credentials = $2 WHERE id = $1`, fixture.accountID, encrypted); err != nil {
		t.Fatal(err)
	}
	var refreshes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/token" {
			refreshes.Add(1)
			time.Sleep(25 * time.Millisecond)
			writeTestJSON(writer, map[string]any{"access_token": "fresh", "token_type": "Bearer", "expires_in": 3600})
			return
		}
		if request.Header.Get("Authorization") != "Bearer fresh" {
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeTestJSON(writer, map[string]string{"emailAddress": "owner@example.com", "historyId": "100"})
	}))
	defer server.Close()
	provider, err := NewGmailProvider(fixture.store.pool, cipher, GmailConfig{ClientID: "client-id", ClientSecret: "client-secret",
		BaseURL: server.URL, PeopleBaseURL: server.URL, TokenURL: server.URL + "/token"})
	if err != nil {
		t.Fatal(err)
	}
	errorsByCall := make(chan error, 8)
	for range 8 {
		go func() {
			_, err := provider.Profile(context.Background(), fixture.accountID)
			errorsByCall <- err
		}()
	}
	for range 8 {
		if err := <-errorsByCall; err != nil {
			t.Fatal(err)
		}
	}
	if refreshes.Load() != 1 {
		t.Fatalf("token refresh count is %d", refreshes.Load())
	}
}

func writeTestJSON(writer http.ResponseWriter, value any) {
	writer.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(writer).Encode(value)
}
