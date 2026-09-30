package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestPaginationRejectsInvalidInputAndKeepsMemoryPages(t *testing.T) {
	for _, query := range []url.Values{
		{"limit": {"0"}}, {"limit": {"101"}}, {"limit": {"bad"}}, {"order": {"random"}}, {"cursor": {"bad"}},
		{"cursor": {encodeCursor(PageCursor{ID: "invalid/id", At: time.Now()})}},
		{"order": {"oldest"}, "cursor": {encodeCursor(PageCursor{ID: "antti", At: time.Now(), Order: "newest"})}},
	} {
		if _, err := parsePage(query); err == nil {
			t.Fatalf("accepted invalid page parameters: %v", query)
		}
	}
	handler, _, credentials := newTestAPI(t)
	load := func(path string) []byte {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		authenticateTestRequest(request, credentials, false)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("page returned %d", response.Code)
		}
		return response.Body.Bytes()
	}
	var first, second struct {
		Data ConversationPage `json:"data"`
	}
	if err := json.Unmarshal(load("/api/v1/conversations?limit=1"), &first); err != nil || len(first.Data.Items) != 1 || first.Data.NextCursor == "" {
		t.Fatal("first conversation page has no continuation")
	}
	if err := json.Unmarshal(load("/api/v1/conversations?limit=1&cursor="+first.Data.NextCursor), &second); err != nil || len(second.Data.Items) != 1 || second.Data.NextCursor != "" || second.Data.Items[0].ID == first.Data.Items[0].ID {
		t.Fatal("second conversation page repeats or loses an item")
	}
	var newest, oldest struct {
		Data ConversationPage `json:"data"`
	}
	if err := json.Unmarshal(load("/api/v1/conversations?limit=2&order=newest"), &newest); err != nil || len(newest.Data.Items) != 2 || !newest.Data.Items[0].Updated.After(newest.Data.Items[1].Updated) {
		t.Fatal("newest conversation order is not chronological")
	}
	if err := json.Unmarshal(load("/api/v1/conversations?limit=2&order=oldest"), &oldest); err != nil || len(oldest.Data.Items) != 2 || !oldest.Data.Items[0].Updated.Before(oldest.Data.Items[1].Updated) {
		t.Fatal("oldest conversation order is not chronological")
	}
	var recent, older struct {
		Data Conversation `json:"data"`
	}
	if err := json.Unmarshal(load("/api/v1/conversations/antti?limit=1"), &recent); err != nil || len(recent.Data.Messages) != 1 || recent.Data.NextCursor == "" {
		t.Fatal("latest message page has no continuation")
	}
	if err := json.Unmarshal(load("/api/v1/conversations/antti?limit=1&cursor="+recent.Data.NextCursor), &older); err != nil || len(older.Data.Messages) != 1 || !older.Data.Messages[0].SentAt.Before(recent.Data.Messages[0].SentAt) {
		t.Fatal("message continuation did not load older mail")
	}
}

func TestMemoryConversationOrdersKeepPinsFirst(t *testing.T) {
	for _, test := range []struct {
		order    string
		pinnedID string
	}{{"newest", "kela"}, {"oldest", "antti"}} {
		store := NewMemoryStore()
		for index := range store.conversations {
			store.conversations[index].PinnedFolders = nil
			if store.conversations[index].ID == test.pinnedID {
				store.conversations[index].PinnedFolders = []string{"all"}
			}
		}
		items, err := store.Conversations(t.Context(), developmentUserID, "all", "all", "", PageRequest{Limit: 2, Order: test.order})
		if err != nil || len(items) != 2 || items[0].ID != test.pinnedID || !items[0].Pinned {
			t.Fatalf("%s order did not keep %s first: %v", test.order, test.pinnedID, err)
		}
	}
}

func TestPostgresPaginationKeepsTiesPinsAndUserBoundary(t *testing.T) {
	fixture := newPostgresFixture(t)
	ctx := t.Context()
	if _, err := fixture.store.pool.Exec(ctx, `INSERT INTO conversations
		(user_id, kind, display_name, primary_mail_account_id, display_address, initials, color, updated_at)
		SELECT $1, 'person', 'Page ' || n, $2, 'page@example.com', 'P', '#555555', '2024-01-01'::timestamptz
		FROM generate_series(1, 105) n`, fixture.userID, fixture.accountID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.pool.Exec(ctx, `INSERT INTO pinned_conversations (folder_id, conversation_id, position)
		SELECT f.id, c.id, 0 FROM folders f JOIN conversations c ON c.user_id = f.user_id
		WHERE c.user_id = $1 AND (f.slug = 'all' AND c.display_name = 'Page 1' OR f.slug = 'school' AND c.display_name = 'Page 2')`, fixture.userID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.pool.Exec(ctx, `UPDATE conversations SET updated_at = CASE display_name
		WHEN 'Page 1' THEN '2023-01-01'::timestamptz WHEN 'Page 2' THEN '2025-01-01'::timestamptz ELSE updated_at END
		WHERE user_id = $1 AND display_name IN ('Page 1', 'Page 2')`, fixture.userID); err != nil {
		t.Fatal(err)
	}
	for _, order := range []string{"newest", "oldest"} {
		items, err := fixture.store.Conversations(ctx, fixture.userID, "all", "all", "Page", PageRequest{Limit: 1, Order: order})
		if err != nil || len(items) == 0 {
			t.Fatalf("%s order returned no conversations: %v", order, err)
		}
		if items[0].Name != "Page 1" || !items[0].Pinned {
			t.Fatalf("%s order did not keep the folder pin first", order)
		}
	}
	oldestPage := PageRequest{Limit: 1, Order: "oldest"}
	items, err := fixture.store.Conversations(ctx, fixture.userID, "all", "all", "Page", oldestPage)
	if err != nil {
		t.Fatal(err)
	}
	firstOldest := conversationPage(items, oldestPage)
	oldestPage, err = parsePage(url.Values{"limit": {"1"}, "order": {"oldest"}, "cursor": {firstOldest.NextCursor}})
	if err != nil {
		t.Fatal(err)
	}
	items, err = fixture.store.Conversations(ctx, fixture.userID, "all", "all", "Page", oldestPage)
	if err != nil || len(items) == 0 || !items[0].Updated.After(firstOldest.Items[0].Updated) {
		t.Fatalf("oldest continuation did not advance chronologically: %v", err)
	}
	page := PageRequest{Limit: 7}
	seen := make(map[string]bool)
	for pass := 0; pass < 20; pass++ {
		items, err := fixture.store.Conversations(ctx, fixture.userID, "all", "all", "Page", page)
		if err != nil || len(items) > 8 {
			t.Fatalf("conversation page failed: %v", err)
		}
		result := conversationPage(items, page)
		if pass == 0 && (len(result.Items) == 0 || result.Items[0].Name != "Page 1") {
			t.Fatal("folder pin was not first")
		}
		for _, item := range result.Items {
			if seen[item.ID] || item.Messages != nil || item.Pinned != (item.Name == "Page 1") {
				t.Fatal("page repeated an item, loaded bodies, or used another folder's pin")
			}
			seen[item.ID] = true
		}
		if result.NextCursor == "" {
			break
		}
		page, err = parsePage(url.Values{"limit": {"7"}, "cursor": {result.NextCursor}})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 105 {
		t.Fatalf("loaded %d conversations, want 105", len(seen))
	}
	other := newPostgresFixture(t)
	items, err = fixture.store.Conversations(ctx, other.userID, "all", "all", "Page", page)
	if err != nil || len(items) != 0 {
		t.Fatal("cursor crossed the user boundary")
	}

	if _, err := fixture.store.pool.Exec(ctx, `INSERT INTO messages
		(thread_id, mail_account_id, provider_message_id, sender_address, recipient_addresses, subject, text_body, sent_at, received_at, sender_kind, author_name)
		SELECT $1, $2, 'paged-' || n, 'alex@example.com', ARRAY['owner@example.com'], 'Page', 'Test message',
		'2024-01-01'::timestamptz, '2024-01-01'::timestamptz, 'them', 'Alex' FROM generate_series(1, 105) n`, fixture.threadID, fixture.accountID); err != nil {
		t.Fatal(err)
	}
	page = PageRequest{Limit: 7}
	seen = make(map[string]bool)
	for pass := 0; pass < 20; pass++ {
		conversation, err := fixture.store.Conversation(ctx, fixture.userID, fixture.conversationID, page)
		if err != nil || len(conversation.Messages) > 7 || conversation.Unread <= len(conversation.Messages) {
			t.Fatalf("message page or total unread count failed: %v", err)
		}
		for _, message := range conversation.Messages {
			if seen[message.ID] {
				t.Fatal("message appeared on two pages")
			}
			seen[message.ID] = true
		}
		if conversation.NextCursor == "" {
			break
		}
		page, err = parsePage(url.Values{"limit": {"7"}, "cursor": {conversation.NextCursor}})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 107 {
		t.Fatalf("loaded %d messages, want 107", len(seen))
	}
	if _, err := fixture.store.Conversation(ctx, other.userID, fixture.conversationID, page); err != errNotFound {
		t.Fatal("message cursor crossed the user boundary")
	}
}
