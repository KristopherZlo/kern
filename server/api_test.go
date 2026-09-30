package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTestAPI(t *testing.T) (http.Handler, *SessionManager, SessionCredentials) {
	t.Helper()
	sessions := NewMemorySessionManager()
	credentials, err := sessions.Create(context.Background(), developmentUserID, "Test browser")
	if err != nil {
		t.Fatal(err)
	}
	handler := NewAPI(NewMemoryStore(), sessions, nil, APIOptions{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return handler, sessions, credentials
}

func authenticateTestRequest(request *http.Request, credentials SessionCredentials, includeCSRF bool) {
	request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: credentials.Token})
	request.AddCookie(&http.Cookie{Name: csrfCookieName, Value: credentials.CSRFToken})
	if includeCSRF {
		request.Header.Set("X-CSRF-Token", credentials.CSRFToken)
	}
}

type testPushSubscriptions struct {
	configuration PushConfiguration
	saved         PushSubscription
	deleted       string
	userID        string
	sessionID     string
}

type flushRecorder struct {
	*httptest.ResponseRecorder
	flushed chan struct{}
	once    sync.Once
}

func (writer *flushRecorder) Flush() {
	writer.ResponseRecorder.Flush()
	writer.once.Do(func() { close(writer.flushed) })
}

func (subscriptions *testPushSubscriptions) Configuration() PushConfiguration {
	return subscriptions.configuration
}

func (subscriptions *testPushSubscriptions) Save(_ context.Context, userID, sessionID string, value PushSubscription) error {
	subscriptions.userID = userID
	subscriptions.sessionID = sessionID
	subscriptions.saved = value
	return nil
}

func (subscriptions *testPushSubscriptions) Delete(_ context.Context, userID, endpoint string) error {
	subscriptions.userID = userID
	subscriptions.deleted = endpoint
	return nil
}

func testConversations(t *testing.T, store *MemoryStore, folderID, accountID, query string) []Conversation {
	t.Helper()
	conversations, err := store.Conversations(context.Background(), developmentUserID, folderID, accountID, query)
	if err != nil {
		t.Fatal(err)
	}
	return conversations
}

func testConversation(t *testing.T, store *MemoryStore, id string) Conversation {
	t.Helper()
	conversation, err := store.Conversation(context.Background(), developmentUserID, id)
	if err != nil {
		t.Fatal(err)
	}
	return conversation
}

func TestAllMailHidesArchiveAndSpam(t *testing.T) {
	store := NewMemoryStore()
	archived := true
	if _, err := store.PatchConversation(context.Background(), developmentUserID, "antti", ConversationPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	spam := true
	if _, err := store.PatchConversation(context.Background(), developmentUserID, "kela", ConversationPatch{Spam: &spam}); err != nil {
		t.Fatal(err)
	}
	if conversations := testConversations(t, store, "all", "all", ""); len(conversations) != 0 {
		t.Fatalf("all mail contains %d hidden conversations", len(conversations))
	}
	if conversations := testConversations(t, store, "archive", "all", ""); len(conversations) != 1 || conversations[0].ID != "antti" {
		t.Fatalf("archive result is %#v", conversations)
	}
	if conversations := testConversations(t, store, "spam", "all", ""); len(conversations) != 1 || conversations[0].ID != "kela" {
		t.Fatalf("spam result is %#v", conversations)
	}
	if conversations := testConversations(t, store, "everything", "all", ""); len(conversations) != 2 {
		t.Fatalf("complete mailbox contains %d conversations", len(conversations))
	}
}

func TestReadStateChangesOneMessage(t *testing.T) {
	store := NewMemoryStore()
	message, err := store.SetReadState(context.Background(), developmentUserID, "k1", "read")
	if err != nil {
		t.Fatal(err)
	}
	if message.ReadState != "read" {
		t.Fatalf("read state is %q", message.ReadState)
	}
	conversation := testConversation(t, store, "kela")
	if conversation.Messages[1].ReadState != "keep" {
		t.Fatalf("second message state changed to %q", conversation.Messages[1].ReadState)
	}
}

func TestReadStateChangesManyMessages(t *testing.T) {
	handler, _, credentials := newTestAPI(t)
	request := httptest.NewRequest(http.MethodPatch, "/api/v1/messages/read-state", strings.NewReader(`{"ids":["k1","k2"],"state":"read"}`))
	request.Header.Set("Content-Type", "application/json")
	authenticateTestRequest(request, credentials, true)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("status is %d, body is %q", response.Code, response.Body.String())
	}
}

func TestReadStateChangesSelectedConversationsAndWholeFolder(t *testing.T) {
	store := NewMemoryStore()
	sessions := NewMemorySessionManager()
	credentials, err := sessions.Create(context.Background(), developmentUserID, "Test browser")
	if err != nil {
		t.Fatal(err)
	}
	handler := NewAPI(store, sessions, nil, APIOptions{}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	request := httptest.NewRequest(http.MethodPatch, "/api/v1/conversations/read-state", strings.NewReader(`{"ids":["kela"],"state":"read"}`))
	request.Header.Set("Content-Type", "application/json")
	authenticateTestRequest(request, credentials, true)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("conversation status is %d, body is %q", response.Code, response.Body.String())
	}
	if unread := unreadMessageCount(testConversation(t, store, "kela").Messages); unread != 0 {
		t.Fatalf("selected conversation has %d unread messages", unread)
	}

	if _, err := store.SetReadState(context.Background(), developmentUserID, "k1", "unread"); err != nil {
		t.Fatal(err)
	}
	request = httptest.NewRequest(http.MethodPatch, "/api/v1/folders/all/read-state", strings.NewReader(`{"accountId":"all","state":"read"}`))
	request.Header.Set("Content-Type", "application/json")
	authenticateTestRequest(request, credentials, true)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("folder status is %d, body is %q", response.Code, response.Body.String())
	}
	if unread := unreadMessageCount(testConversation(t, store, "kela").Messages); unread != 0 {
		t.Fatalf("folder still has %d unread messages", unread)
	}
}

func TestTrashSelectedConversations(t *testing.T) {
	store := NewMemoryStore()
	sessions := NewMemorySessionManager()
	credentials, err := sessions.Create(context.Background(), developmentUserID, "Test browser")
	if err != nil {
		t.Fatal(err)
	}
	handler := NewAPI(store, sessions, nil, APIOptions{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	request := httptest.NewRequest(http.MethodDelete, "/api/v1/conversations", strings.NewReader(`{"ids":["kela"]}`))
	request.Header.Set("Content-Type", "application/json")
	authenticateTestRequest(request, credentials, true)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("status is %d, body is %q", response.Code, response.Body.String())
	}
	if _, err := store.Conversation(context.Background(), developmentUserID, "kela"); !errors.Is(err, errNotFound) {
		t.Fatalf("trashed conversation error is %v", err)
	}
}

func TestConversationListContainsSummaries(t *testing.T) {
	store := NewMemoryStore()
	conversations := testConversations(t, store, "everything", "all", "")
	if len(conversations) == 0 {
		t.Fatal("conversation list is empty")
	}
	for _, conversation := range conversations {
		if conversation.Messages != nil {
			t.Fatalf("conversation %q contains message bodies", conversation.ID)
		}
	}
	var kela *Conversation
	for index := range conversations {
		if conversations[index].ID == "kela" {
			kela = &conversations[index]
			break
		}
	}
	if kela == nil || kela.Unread != 2 {
		t.Fatalf("Kela summary is %#v", kela)
	}
	detail := testConversation(t, store, "kela")
	if len(detail.Messages) != 2 {
		t.Fatalf("conversation detail contains %d messages", len(detail.Messages))
	}
}

func TestFolderCountsDoNotDependOnOpenFolder(t *testing.T) {
	store := NewMemoryStore()
	folders, err := store.Folders(context.Background(), developmentUserID, "gmail")
	if err != nil {
		t.Fatal(err)
	}
	conversations := testConversations(t, store, "all", "gmail", "")
	want := 0
	for _, conversation := range conversations {
		want += conversation.Unread
	}
	for _, folder := range folders {
		if folder.ID == "all" {
			if folder.UnreadCount != want {
				t.Fatalf("all-mail count is %d, want %d", folder.UnreadCount, want)
			}
			return
		}
	}
	t.Fatal("all-mail folder is missing")
}

func TestConversationSearchUsesMessageText(t *testing.T) {
	store := NewMemoryStore()
	conversations := testConversations(t, store, "everything", "all", "we have received")
	if len(conversations) != 1 || conversations[0].ID != "kela" {
		t.Fatalf("search result is %#v", conversations)
	}
	if conversations[0].Messages != nil {
		t.Fatal("search result contains message bodies")
	}
}

func TestConversationSearchUsesAttachmentName(t *testing.T) {
	store := NewMemoryStore()
	store.conversations[0].Messages[0].Attachments = []Attachment{{ID: "attachment-1", Name: "course-schedule.pdf"}}
	conversations := testConversations(t, store, "everything", "all", "schedule.pdf")
	if len(conversations) != 1 || conversations[0].ID != "antti" {
		t.Fatalf("search result is %#v", conversations)
	}
	if conversations[0].Messages != nil {
		t.Fatal("search result contains message bodies")
	}
}

func TestConversationCanUseCustomFolder(t *testing.T) {
	store := NewMemoryStore()
	folder, err := store.CreateFolder(context.Background(), developmentUserID, "Projects", "folder", nil)
	if err != nil {
		t.Fatal(err)
	}
	folderIDs := []string{"people", folder.ID}
	conversation, err := store.PatchConversation(context.Background(), developmentUserID, "antti", ConversationPatch{FolderIDs: &folderIDs})
	if err != nil {
		t.Fatal(err)
	}
	if !contains(conversation.Folders, folder.ID) {
		t.Fatalf("conversation folders are %#v", conversation.Folders)
	}
	unknown := []string{"missing"}
	unpinned := false
	if _, err := store.PatchConversation(context.Background(), developmentUserID, "antti", ConversationPatch{Pinned: &unpinned, FolderIDs: &unknown}); !errors.Is(err, errInvalid) {
		t.Fatalf("unknown folder error is %v", err)
	}
	unchanged := testConversation(t, store, "antti")
	if !unchanged.Pinned {
		t.Fatal("invalid patch changed another conversation field")
	}
}

func TestConversationPinsStayInTheirFolder(t *testing.T) {
	store := NewMemoryStore()
	pinned, unpinned := true, false
	if _, err := store.PatchConversation(t.Context(), developmentUserID, "antti", ConversationPatch{Pinned: &pinned, PinFolder: "school"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PatchConversation(t.Context(), developmentUserID, "antti", ConversationPatch{Pinned: &unpinned, PinFolder: "all"}); err != nil {
		t.Fatal(err)
	}
	all := testConversations(t, store, "all", "all", "")
	school := testConversations(t, store, "school", "all", "")
	var allPinned, schoolPinned bool
	for _, conversation := range all {
		if conversation.ID == "antti" {
			allPinned = conversation.Pinned
		}
	}
	for _, conversation := range school {
		if conversation.ID == "antti" {
			schoolPinned = conversation.Pinned
		}
	}
	if allPinned || !schoolPinned {
		t.Fatalf("all pins are %#v and school pins are %#v", all, school)
	}
}

func TestSavedDraftAppearsInConversation(t *testing.T) {
	store := NewMemoryStore()
	_, err := store.SaveDraft(context.Background(), developmentUserID, "antti", Draft{
		AccountID: "school", ThreadID: "thread-tcp", Recipients: []Recipient{{Address: "antti.virtanen@edu.vamk.fi"}}, CC: []Recipient{{Address: "teacher@example.com"}},
		Subject: "TCP/IP Course", Body: "I will attend.", HTML: "<p>I will <strong>attend</strong>.</p>",
	})
	if err != nil {
		t.Fatal(err)
	}
	conversation := testConversation(t, store, "antti")
	if conversation.Draft != "I will attend." || conversation.DraftHTML != "<p>I will <strong>attend</strong>.</p>" || conversation.DraftAccount != "school" ||
		conversation.DraftThread != "thread-tcp" || len(conversation.DraftCC) != 1 || conversation.DraftCC[0] != "teacher@example.com" {
		t.Fatalf("draft is %#v", conversation)
	}
}

func TestStandaloneDraftRoute(t *testing.T) {
	server, _, credentials := newTestAPI(t)
	save := httptest.NewRequest(http.MethodPut, "/api/v1/drafts/new", bytes.NewBufferString(
		`{"accountId":"school","recipients":[{"address":"alex@example.com"}],"subject":"New project","body":"Draft body"}`))
	authenticateTestRequest(save, credentials, true)
	saved := httptest.NewRecorder()
	server.ServeHTTP(saved, save)
	if saved.Code != http.StatusOK {
		t.Fatalf("save status is %d and body is %q", saved.Code, saved.Body.String())
	}
	load := httptest.NewRequest(http.MethodGet, "/api/v1/drafts/new", nil)
	authenticateTestRequest(load, credentials, false)
	loaded := httptest.NewRecorder()
	server.ServeHTTP(loaded, load)
	var body struct {
		Data *Draft `json:"data"`
	}
	if loaded.Code != http.StatusOK || json.Unmarshal(loaded.Body.Bytes(), &body) != nil || body.Data == nil || body.Data.Subject != "New project" {
		t.Fatalf("loaded draft status is %d and body is %q", loaded.Code, loaded.Body.String())
	}
}

func TestLiveEventsStayInsideOneUser(t *testing.T) {
	store := NewMemoryStore()
	firstEvents, stopFirst := store.Subscribe("first-user")
	defer stopFirst()
	secondEvents, stopSecond := store.Subscribe("second-user")
	defer stopSecond()
	pinned := false
	if _, err := store.PatchConversation(context.Background(), "first-user", "antti", ConversationPatch{Pinned: &pinned}); err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-firstEvents:
		if event.Type != "conversation.updated" || event.ID != "antti" {
			t.Fatalf("first user event is %#v", event)
		}
	default:
		t.Fatal("first user received no event")
	}
	select {
	case event := <-secondEvents:
		t.Fatalf("second user received %#v", event)
	default:
	}
}

func TestOutgoingMessageSupportsTwoRecipients(t *testing.T) {
	store := NewMemoryStore()
	if _, err := store.SetAccountSignature(context.Background(), developmentUserID, "gmail", "Emma\nKern", `<strong>Emma</strong><script>bad()</script>`); err != nil {
		t.Fatal(err)
	}
	result, err := store.CreateOutgoing(context.Background(), developmentUserID, OutgoingMessage{
		AccountID: "gmail", Subject: "Status report", Body: "The report is ready.",
		HTML:       `<p>The report is <strong>ready</strong>.<script>alert(1)</script></p>`,
		Recipients: []Recipient{{Address: "alex@example.com"}, {Address: "sam@example.com"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.ConversationID == "" || result.OutboxID == "" || result.SendAt.Sub(result.QueuedAt) != outboxUndoWindow {
		t.Fatalf("outbox result is %#v", result)
	}
	if result.Message.Delivery != "waiting" {
		t.Fatalf("message must wait for a provider, got %q", result.Message.Delivery)
	}
	if !strings.Contains(result.Message.HTML, "<strong>ready</strong>") || strings.Contains(result.Message.HTML, "script") {
		t.Fatalf("sanitized outgoing HTML is %q", result.Message.HTML)
	}
	if !strings.Contains(strings.Join(result.Message.Body, "\n"), "-- \nEmma\nKern") ||
		!strings.Contains(result.Message.HTML, `data-kern-section="signature"`) || !strings.Contains(result.Message.HTML, "<strong>Emma</strong>") {
		t.Fatalf("outgoing signature is text %#v and HTML %q", result.Message.Body, result.Message.HTML)
	}
	if err := store.CancelOutgoing(context.Background(), developmentUserID, result.OutboxID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Conversation(context.Background(), developmentUserID, result.ConversationID); !errors.Is(err, errNotFound) {
		t.Fatalf("canceled conversation error is %v", err)
	}
	draft, err := store.StandaloneDraft(context.Background(), developmentUserID)
	if err != nil || draft.Body != "The report is ready." || len(draft.Recipients) != 2 {
		t.Fatalf("restored standalone draft is %#v, error is %v", draft, err)
	}
}

func TestOutgoingMessageRejectsDuplicateCopyRecipient(t *testing.T) {
	store := NewMemoryStore()
	_, err := store.CreateOutgoing(context.Background(), developmentUserID, OutgoingMessage{
		AccountID: "gmail", Subject: "Status report", Body: "The report is ready.",
		Recipients: []Recipient{{Address: "alex@example.com"}}, CC: []Recipient{{Address: "ALEX@example.com"}},
	})
	if !errors.Is(err, errInvalid) {
		t.Fatalf("duplicate recipient error is %v", err)
	}
}

func TestOutgoingMessageUsesValidatedUndoWindow(t *testing.T) {
	store := NewMemoryStore()
	message := OutgoingMessage{
		AccountID: "gmail", Subject: "Status report", Body: "The report is ready.",
		Recipients: []Recipient{{Address: "alex@example.com"}}, SendDelaySeconds: 30,
	}
	result, err := store.CreateOutgoing(context.Background(), developmentUserID, message)
	if err != nil {
		t.Fatal(err)
	}
	if result.SendAt.Sub(result.QueuedAt) != 30*time.Second {
		t.Fatalf("undo window is %s", result.SendAt.Sub(result.QueuedAt))
	}
	message.SubmissionID = "different-submission"
	message.SendDelaySeconds = 12
	if _, err := store.CreateOutgoing(context.Background(), developmentUserID, message); !errors.Is(err, errInvalid) {
		t.Fatalf("invalid undo window error is %v", err)
	}
}

func TestOutgoingMessageReusesKnownConversation(t *testing.T) {
	store := NewMemoryStore()
	result, err := store.CreateOutgoing(context.Background(), developmentUserID, OutgoingMessage{
		AccountID: "school", Subject: "New course topic", Body: "A new question.",
		Recipients: []Recipient{{Name: "Antti Virtanen", Address: "antti.virtanen@edu.vamk.fi"}},
	})
	if err != nil || result.ConversationID != "antti" {
		t.Fatalf("reused conversation result is %#v, error is %v", result, err)
	}
	if err := store.CancelOutgoing(context.Background(), developmentUserID, result.OutboxID); err != nil {
		t.Fatal(err)
	}
	conversation, err := store.Conversation(context.Background(), developmentUserID, "antti")
	if err != nil || len(conversation.Messages) != 3 || conversation.Draft != "A new question." {
		t.Fatalf("canceled reused conversation is %#v, error is %v", conversation, err)
	}
}

func TestOutboxEndpointCancelsWaitingMessage(t *testing.T) {
	sessions := NewMemorySessionManager()
	credentials, err := sessions.Create(context.Background(), developmentUserID, "Test browser")
	if err != nil {
		t.Fatal(err)
	}
	triggered := false
	server := NewAPI(NewMemoryStore(), sessions, nil, APIOptions{TriggerOutbox: func() { triggered = true }},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	create := httptest.NewRequest(http.MethodPost, "/api/v1/outbox", bytes.NewBufferString(
		`{"accountId":"gmail","recipients":[{"address":"alex@example.com"}],"subject":"Status","body":"Draft body"}`))
	authenticateTestRequest(create, credentials, true)
	created := httptest.NewRecorder()
	server.ServeHTTP(created, create)
	if created.Code != http.StatusAccepted {
		t.Fatalf("create status is %d: %s", created.Code, created.Body.String())
	}
	if !triggered {
		t.Fatal("outbox worker was not triggered")
	}
	var body struct {
		Data OutgoingResult `json:"data"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	cancel := httptest.NewRequest(http.MethodDelete, "/api/v1/outbox/"+body.Data.OutboxID, nil)
	authenticateTestRequest(cancel, credentials, true)
	canceled := httptest.NewRecorder()
	server.ServeHTTP(canceled, cancel)
	if canceled.Code != http.StatusNoContent {
		t.Fatalf("cancel status is %d: %s", canceled.Code, canceled.Body.String())
	}
}

func TestReadStateEndpointRejectsInvalidState(t *testing.T) {
	server, _, credentials := newTestAPI(t)
	request := httptest.NewRequest(http.MethodPatch, "/api/v1/messages/k1/read-state", bytes.NewBufferString(`{"state":"opened"}`))
	authenticateTestRequest(request, credentials, true)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status is %d", response.Code)
	}
}

func TestCreateFolderEndpoint(t *testing.T) {
	server, _, credentials := newTestAPI(t)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/folders", bytes.NewBufferString(`{"name":"Projects","icon":"folder","rules":[{"field":"sender_domain","value":"example.com"}]}`))
	authenticateTestRequest(request, credentials, true)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("status is %d: %s", response.Code, response.Body.String())
	}
	var body struct {
		Data Folder `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Data.Name != "Projects" || body.Data.System {
		t.Fatalf("folder is %#v", body.Data)
	}
	update := httptest.NewRequest(http.MethodPatch, "/api/v1/folders/"+body.Data.ID,
		bytes.NewBufferString(`{"name":"Clients","icon":"work","rules":[{"field":"automated","value":"false"}]}`))
	authenticateTestRequest(update, credentials, true)
	updateResponse := httptest.NewRecorder()
	server.ServeHTTP(updateResponse, update)
	var updated struct {
		Data Folder `json:"data"`
	}
	if err := json.Unmarshal(updateResponse.Body.Bytes(), &updated); updateResponse.Code != http.StatusOK || err != nil ||
		updated.Data.Name != "Clients" || updated.Data.Icon != "work" || len(updated.Data.Rules) != 1 || updated.Data.Rules[0].Field != "automated" {
		t.Fatalf("updated folder is %#v, status is %d, error is %v", updated.Data, updateResponse.Code, err)
	}
}

func TestAccountLifecycleEndpoints(t *testing.T) {
	store := NewMemoryStore()
	sessions := NewMemorySessionManager()
	credentials, err := sessions.Create(t.Context(), developmentUserID, "Account browser")
	if err != nil {
		t.Fatal(err)
	}
	triggered := ""
	server := NewAPI(store, sessions, nil, APIOptions{TriggerAccountSync: func(accountID string) { triggered = accountID }},
		slog.New(slog.NewTextHandler(io.Discard, nil)))

	setDefault := httptest.NewRequest(http.MethodPatch, "/api/v1/accounts/school", bytes.NewBufferString(`{"defaultSender":true}`))
	authenticateTestRequest(setDefault, credentials, true)
	setDefaultResponse := httptest.NewRecorder()
	server.ServeHTTP(setDefaultResponse, setDefault)
	if setDefaultResponse.Code != http.StatusOK {
		t.Fatalf("default status is %d: %s", setDefaultResponse.Code, setDefaultResponse.Body.String())
	}
	accounts, err := store.Accounts(t.Context(), developmentUserID)
	if err != nil || !accounts[1].DefaultSender || accounts[0].DefaultSender {
		t.Fatalf("accounts are %#v, error is %v", accounts, err)
	}

	signature := httptest.NewRequest(http.MethodPatch, "/api/v1/accounts/school", bytes.NewBufferString(
		`{"signature":"Emma Laine","signatureHtml":"<strong>Emma Laine</strong><script>bad()</script>"}`))
	authenticateTestRequest(signature, credentials, true)
	signatureResponse := httptest.NewRecorder()
	server.ServeHTTP(signatureResponse, signature)
	var signatureBody struct {
		Data Account `json:"data"`
	}
	if err := json.Unmarshal(signatureResponse.Body.Bytes(), &signatureBody); signatureResponse.Code != http.StatusOK || err != nil ||
		strings.Contains(signatureBody.Data.SignatureHTML, "script") || signatureBody.Data.SignatureHTML != "<strong>Emma Laine</strong>" {
		t.Fatalf("signature status is %d: %s", signatureResponse.Code, signatureResponse.Body.String())
	}

	syncRequest := httptest.NewRequest(http.MethodPost, "/api/v1/accounts/school/sync", nil)
	authenticateTestRequest(syncRequest, credentials, true)
	syncResponse := httptest.NewRecorder()
	server.ServeHTTP(syncResponse, syncRequest)
	if syncResponse.Code != http.StatusAccepted || triggered != "school" {
		t.Fatalf("sync status is %d and account is %q", syncResponse.Code, triggered)
	}

	remove := httptest.NewRequest(http.MethodDelete, "/api/v1/accounts/gmail", nil)
	authenticateTestRequest(remove, credentials, true)
	removeResponse := httptest.NewRecorder()
	server.ServeHTTP(removeResponse, remove)
	if removeResponse.Code != http.StatusNoContent {
		t.Fatalf("delete status is %d: %s", removeResponse.Code, removeResponse.Body.String())
	}

	removeLast := httptest.NewRequest(http.MethodDelete, "/api/v1/accounts/school", nil)
	authenticateTestRequest(removeLast, credentials, true)
	removeLastResponse := httptest.NewRecorder()
	server.ServeHTTP(removeLastResponse, removeLast)
	if removeLastResponse.Code != http.StatusConflict {
		t.Fatalf("last account status is %d: %s", removeLastResponse.Code, removeLastResponse.Body.String())
	}
}

func TestAttachmentUploadEndpoint(t *testing.T) {
	store := NewMemoryStore()
	sessions := NewMemorySessionManager()
	credentials, err := sessions.Create(t.Context(), developmentUserID, "Attachment browser")
	if err != nil {
		t.Fatal(err)
	}
	server := NewAPI(store, sessions, nil, APIOptions{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var requestBody bytes.Buffer
	multipartWriter := multipart.NewWriter(&requestBody)
	part, err := multipartWriter.CreateFormFile("file", `C:\fakepath\report.txt`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte("attachment content")); err != nil {
		t.Fatal(err)
	}
	if err := multipartWriter.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/attachments", &requestBody)
	request.Header.Set("Content-Type", multipartWriter.FormDataContentType())
	authenticateTestRequest(request, credentials, true)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("status is %d: %s", response.Code, response.Body.String())
	}
	var body struct {
		Data Attachment `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Data.ID == "" || body.Data.Name != "report.txt" || body.Data.Size != int64(len("attachment content")) ||
		!strings.HasPrefix(body.Data.Type, "text/plain") {
		t.Fatalf("attachment is %#v", body.Data)
	}
	if _, err := store.SaveDraft(t.Context(), developmentUserID, "antti", Draft{AccountID: "gmail",
		Recipients: []Recipient{{Address: "antti@example.fi"}}, Subject: "Status", Body: "Draft",
		AttachmentIDs: []string{body.Data.ID}}); err != nil {
		t.Fatal(err)
	}
	conversation := testConversation(t, store, "antti")
	if len(conversation.DraftAttachments) != 1 || conversation.DraftAttachments[0].ID != body.Data.ID {
		t.Fatalf("draft attachments are %#v", conversation.DraftAttachments)
	}
	if _, err := store.SaveDraft(t.Context(), "another-user", "antti", Draft{AccountID: "gmail",
		Recipients: []Recipient{{Address: "antti@example.fi"}}, Subject: "Status", Body: "Draft",
		AttachmentIDs: []string{body.Data.ID}}); !errors.Is(err, errInvalid) {
		t.Fatalf("cross-user draft error is %v", err)
	}
}

func TestAttachmentUploadAcceptsInlineImage(t *testing.T) {
	store := NewMemoryStore()
	sessions := NewMemorySessionManager()
	credentials, err := sessions.Create(t.Context(), developmentUserID, "Inline image browser")
	if err != nil {
		t.Fatal(err)
	}
	server := NewAPI(store, sessions, nil, APIOptions{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var requestBody bytes.Buffer
	multipartWriter := multipart.NewWriter(&requestBody)
	part, err := multipartWriter.CreateFormFile("file", "diagram.png")
	if err != nil {
		t.Fatal(err)
	}
	imageData := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	if _, err := part.Write(imageData); err != nil {
		t.Fatal(err)
	}
	if err := multipartWriter.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/attachments?inline=true", &requestBody)
	request.Header.Set("Content-Type", multipartWriter.FormDataContentType())
	authenticateTestRequest(request, credentials, true)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("status is %d: %s", response.Code, response.Body.String())
	}
	var body struct {
		Data Attachment `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.Data.Inline || !strings.HasPrefix(body.Data.Type, "image/png") || body.Data.ContentID != "kern-"+body.Data.ID {
		t.Fatalf("inline attachment is %#v", body.Data)
	}
}

func TestAttachmentUploadRejectsInlineText(t *testing.T) {
	server, _, credentials := newTestAPI(t)
	var requestBody bytes.Buffer
	multipartWriter := multipart.NewWriter(&requestBody)
	part, err := multipartWriter.CreateFormFile("file", "notes.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte("not an image")); err != nil {
		t.Fatal(err)
	}
	if err := multipartWriter.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/attachments?inline=true", &requestBody)
	request.Header.Set("Content-Type", multipartWriter.FormDataContentType())
	authenticateTestRequest(request, credentials, true)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status is %d: %s", response.Code, response.Body.String())
	}
}

func TestAttachmentUploadRejectsMissingFile(t *testing.T) {
	server, _, credentials := newTestAPI(t)
	var requestBody bytes.Buffer
	multipartWriter := multipart.NewWriter(&requestBody)
	if err := multipartWriter.WriteField("note", "not a file"); err != nil {
		t.Fatal(err)
	}
	if err := multipartWriter.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/attachments", &requestBody)
	request.Header.Set("Content-Type", multipartWriter.FormDataContentType())
	authenticateTestRequest(request, credentials, true)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status is %d: %s", response.Code, response.Body.String())
	}
}

func TestUnknownJSONFieldIsRejected(t *testing.T) {
	server, _, credentials := newTestAPI(t)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/outbox", bytes.NewBufferString(`{"accountId":"gmail","recipients":[{"address":"a@example.com"}],"subject":"Hello","body":"Text","unexpected":"value"}`))
	authenticateTestRequest(request, credentials, true)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status is %d", response.Code)
	}
}

func TestProtectedEndpointRequiresSession(t *testing.T) {
	server, _, _ := newTestAPI(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/accounts", nil)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status is %d", response.Code)
	}
}

func TestWriteEndpointRequiresCSRFToken(t *testing.T) {
	server, _, credentials := newTestAPI(t)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/folders", bytes.NewBufferString(`{"name":"Projects","icon":"folder","rules":[]}`))
	authenticateTestRequest(request, credentials, false)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("status is %d", response.Code)
	}
}

func TestRevokedSessionCannotAccessMail(t *testing.T) {
	server, sessions, credentials := newTestAPI(t)
	if err := sessions.Revoke(context.Background(), developmentUserID, credentials.Session.ID); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/accounts", nil)
	authenticateTestRequest(request, credentials, false)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status is %d", response.Code)
	}
}

func TestRevokedSessionEndsEventStream(t *testing.T) {
	sessions := NewMemorySessionManager()
	credentials, err := sessions.Create(t.Context(), developmentUserID, "Event browser")
	if err != nil {
		t.Fatal(err)
	}
	server := NewAPI(NewMemoryStore(), sessions, nil, APIOptions{eventKeepAlive: 10 * time.Millisecond}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	request := httptest.NewRequest(http.MethodGet, "/api/v1/events", nil)
	authenticateTestRequest(request, credentials, false)
	response := &flushRecorder{ResponseRecorder: httptest.NewRecorder(), flushed: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		server.ServeHTTP(response, request)
		close(done)
	}()
	select {
	case <-response.flushed:
	case <-time.After(time.Second):
		t.Fatal("event stream did not start")
	}
	if err := sessions.Revoke(t.Context(), developmentUserID, credentials.Session.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("event stream stayed open after session revocation")
	}
}

func TestSessionEndpointRevokesAnotherDevice(t *testing.T) {
	server, sessions, current := newTestAPI(t)
	other, err := sessions.Create(context.Background(), developmentUserID, "Other browser")
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodDelete, "/api/v1/sessions/"+other.Session.ID, nil)
	authenticateTestRequest(request, current, true)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("status is %d: %s", response.Code, response.Body.String())
	}
	if _, err := sessions.Find(context.Background(), other.Token); !errors.Is(err, errNotFound) {
		t.Fatalf("revoked session error is %v", err)
	}
}

func TestGoogleDisablesDevelopmentLogin(t *testing.T) {
	server := NewAPI(NewMemoryStore(), NewMemorySessionManager(), &GoogleOAuth{}, APIOptions{AllowDevelopmentAuth: true}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	request := httptest.NewRequest(http.MethodPost, "/api/v1/auth/development", bytes.NewBufferString(`{}`))
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound || len(response.Result().Cookies()) != 0 {
		t.Fatal("Google configuration must disable the shared development login")
	}
}

func TestMicrosoftDisablesDevelopmentLogin(t *testing.T) {
	server := NewAPI(NewMemoryStore(), NewMemorySessionManager(), nil, APIOptions{
		AllowDevelopmentAuth: true,
		Microsoft:            &MicrosoftOAuth{},
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	request := httptest.NewRequest(http.MethodPost, "/api/v1/auth/development", bytes.NewBufferString(`{}`))
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound || len(response.Result().Cookies()) != 0 {
		t.Fatal("Microsoft configuration must disable the shared development login")
	}
}

func TestDevelopmentLoginSetsSessionCookies(t *testing.T) {
	sessions := NewMemorySessionManager()
	server := NewAPI(NewMemoryStore(), sessions, nil, APIOptions{AllowDevelopmentAuth: true}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	request := httptest.NewRequest(http.MethodPost, "/api/v1/auth/development", bytes.NewBufferString(`{}`))
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("status is %d: %s", response.Code, response.Body.String())
	}
	cookies := response.Result().Cookies()
	if len(cookies) != 2 || !cookies[0].HttpOnly || cookies[1].HttpOnly {
		t.Fatalf("session cookies are %#v", cookies)
	}
}

func TestPushSubscriptionUsesCurrentSession(t *testing.T) {
	sessions := NewMemorySessionManager()
	credentials, err := sessions.Create(t.Context(), developmentUserID, "Push browser")
	if err != nil {
		t.Fatal(err)
	}
	push := &testPushSubscriptions{configuration: PushConfiguration{Enabled: true, PublicKey: "public-key"}}
	server := NewAPI(NewMemoryStore(), sessions, nil, APIOptions{PushSubscriptions: push}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	configurationRequest := httptest.NewRequest(http.MethodGet, "/api/v1/settings/push", nil)
	authenticateTestRequest(configurationRequest, credentials, false)
	configurationResponse := httptest.NewRecorder()
	server.ServeHTTP(configurationResponse, configurationRequest)
	if configurationResponse.Code != http.StatusOK || !strings.Contains(configurationResponse.Body.String(), `"publicKey":"public-key"`) {
		t.Fatalf("push configuration response is %d %s", configurationResponse.Code, configurationResponse.Body.String())
	}

	endpoint := "https://push.example.test/subscription"
	saveRequest := httptest.NewRequest(http.MethodPut, "/api/v1/settings/push-subscription", bytes.NewBufferString(
		`{"endpoint":"`+endpoint+`","keys":{"p256dh":"key","auth":"secret"}}`))
	authenticateTestRequest(saveRequest, credentials, true)
	saveResponse := httptest.NewRecorder()
	server.ServeHTTP(saveResponse, saveRequest)
	if saveResponse.Code != http.StatusNoContent || push.saved.Endpoint != endpoint || push.userID != developmentUserID || push.sessionID != credentials.Session.ID {
		t.Fatalf("push save response is %d and record is %#v", saveResponse.Code, push)
	}

	deleteRequest := httptest.NewRequest(http.MethodDelete, "/api/v1/settings/push-subscription", bytes.NewBufferString(`{"endpoint":"`+endpoint+`"}`))
	authenticateTestRequest(deleteRequest, credentials, true)
	deleteResponse := httptest.NewRecorder()
	server.ServeHTTP(deleteResponse, deleteRequest)
	if deleteResponse.Code != http.StatusNoContent || push.deleted != endpoint {
		t.Fatalf("push delete response is %d and endpoint is %q", deleteResponse.Code, push.deleted)
	}
}

func TestGoogleLoginReportsMissingConfiguration(t *testing.T) {
	server, _, _ := newTestAPI(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/auth/google/start", nil)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status is %d", response.Code)
	}
}

func TestAuthProvidersReportsConfiguredProviders(t *testing.T) {
	server := NewAPI(NewMemoryStore(), NewMemorySessionManager(), nil, APIOptions{Microsoft: &MicrosoftOAuth{}},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	request := httptest.NewRequest(http.MethodGet, "/api/v1/auth/providers", nil)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Body.String() != "{\"data\":{\"google\":false,\"microsoft\":true}}\n" {
		t.Fatalf("provider response is %d %s", response.Code, response.Body.String())
	}
}
