package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAllMailHidesArchiveAndSpam(t *testing.T) {
	store := NewMemoryStore()
	archived := true
	if _, err := store.PatchConversation("antti", ConversationPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	spam := true
	if _, err := store.PatchConversation("kela", ConversationPatch{Spam: &spam}); err != nil {
		t.Fatal(err)
	}
	if conversations := store.Conversations("all", "all", ""); len(conversations) != 0 {
		t.Fatalf("all mail contains %d hidden conversations", len(conversations))
	}
	if conversations := store.Conversations("archive", "all", ""); len(conversations) != 1 || conversations[0].ID != "antti" {
		t.Fatalf("archive result is %#v", conversations)
	}
	if conversations := store.Conversations("spam", "all", ""); len(conversations) != 1 || conversations[0].ID != "kela" {
		t.Fatalf("spam result is %#v", conversations)
	}
	if conversations := store.Conversations("everything", "all", ""); len(conversations) != 2 {
		t.Fatalf("complete mailbox contains %d conversations", len(conversations))
	}
}

func TestReadStateChangesOneMessage(t *testing.T) {
	store := NewMemoryStore()
	message, err := store.SetReadState("k1", "read")
	if err != nil {
		t.Fatal(err)
	}
	if message.ReadState != "read" {
		t.Fatalf("read state is %q", message.ReadState)
	}
	conversation, err := store.Conversation("kela")
	if err != nil {
		t.Fatal(err)
	}
	if conversation.Messages[1].ReadState != "keep" {
		t.Fatalf("second message state changed to %q", conversation.Messages[1].ReadState)
	}
}

func TestConversationListContainsSummaries(t *testing.T) {
	store := NewMemoryStore()
	conversations := store.Conversations("everything", "all", "")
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
	detail, err := store.Conversation("kela")
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Messages) != 2 {
		t.Fatalf("conversation detail contains %d messages", len(detail.Messages))
	}
}

func TestConversationSearchUsesMessageText(t *testing.T) {
	store := NewMemoryStore()
	conversations := store.Conversations("everything", "all", "we have received")
	if len(conversations) != 1 || conversations[0].ID != "kela" {
		t.Fatalf("search result is %#v", conversations)
	}
	if conversations[0].Messages != nil {
		t.Fatal("search result contains message bodies")
	}
}

func TestConversationCanUseCustomFolder(t *testing.T) {
	store := NewMemoryStore()
	folder, err := store.CreateFolder("Projects", "folder", nil)
	if err != nil {
		t.Fatal(err)
	}
	folderIDs := []string{"people", folder.ID}
	conversation, err := store.PatchConversation("antti", ConversationPatch{FolderIDs: &folderIDs})
	if err != nil {
		t.Fatal(err)
	}
	if !contains(conversation.Folders, folder.ID) {
		t.Fatalf("conversation folders are %#v", conversation.Folders)
	}
	unknown := []string{"missing"}
	unpinned := false
	if _, err := store.PatchConversation("antti", ConversationPatch{Pinned: &unpinned, FolderIDs: &unknown}); !errors.Is(err, errInvalid) {
		t.Fatalf("unknown folder error is %v", err)
	}
	unchanged, err := store.Conversation("antti")
	if err != nil {
		t.Fatal(err)
	}
	if !unchanged.Pinned {
		t.Fatal("invalid patch changed another conversation field")
	}
}

func TestSavedDraftAppearsInConversation(t *testing.T) {
	store := NewMemoryStore()
	_, err := store.SaveDraft("antti", Draft{
		AccountID: "school", Recipients: []Recipient{{Address: "antti.virtanen@edu.vamk.fi"}}, Subject: "TCP/IP Course", Body: "I will attend.",
	})
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := store.Conversation("antti")
	if err != nil {
		t.Fatal(err)
	}
	if conversation.Draft != "I will attend." {
		t.Fatalf("draft is %q", conversation.Draft)
	}
}

func TestOutgoingMessageSupportsTwoRecipients(t *testing.T) {
	store := NewMemoryStore()
	result, err := store.CreateOutgoing(OutgoingMessage{
		AccountID: "gmail", Subject: "Status report", Body: "The report is ready.",
		Recipients: []Recipient{{Address: "alex@example.com"}, {Address: "sam@example.com"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.ConversationID == "" {
		t.Fatal("outbox result has no conversation ID")
	}
	if result.Message.Delivery != "waiting" {
		t.Fatalf("message must wait for a provider, got %q", result.Message.Delivery)
	}
}

func TestReadStateEndpointRejectsInvalidState(t *testing.T) {
	server := NewAPI(NewMemoryStore(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	request := httptest.NewRequest(http.MethodPatch, "/api/v1/messages/k1/read-state", bytes.NewBufferString(`{"state":"opened"}`))
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status is %d", response.Code)
	}
}

func TestCreateFolderEndpoint(t *testing.T) {
	server := NewAPI(NewMemoryStore(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	request := httptest.NewRequest(http.MethodPost, "/api/v1/folders", bytes.NewBufferString(`{"name":"Projects","icon":"folder","rules":[{"field":"sender_domain","value":"example.com"}]}`))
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
}

func TestUnknownJSONFieldIsRejected(t *testing.T) {
	server := NewAPI(NewMemoryStore(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	request := httptest.NewRequest(http.MethodPost, "/api/v1/outbox", bytes.NewBufferString(`{"accountId":"gmail","recipients":[{"address":"a@example.com"}],"subject":"Hello","body":"Text","html":"unsafe"}`))
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status is %d", response.Code)
	}
}
