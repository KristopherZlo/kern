package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type postgresFixture struct {
	store          *PostgresStore
	userID         string
	accountID      string
	conversationID string
	threadID       string
	firstMessageID string
}

func newPostgresFixture(t *testing.T) postgresFixture {
	t.Helper()
	databaseURL := os.Getenv("KERN_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("KERN_TEST_DATABASE_URL is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := RunMigrations(ctx, pool); err != nil {
		t.Fatal(err)
	}
	fixture := postgresFixture{store: NewPostgresStore(pool)}
	if err := pool.QueryRow(ctx, "SELECT gen_random_uuid()::text").Scan(&fixture.userID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.EnsureUser(ctx, fixture.userID, fixture.userID+"@test.invalid"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupContext, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanupCancel()
		_, _ = pool.Exec(cleanupContext, "DELETE FROM users WHERE id = $1", fixture.userID)
	})
	if err := pool.QueryRow(ctx, `INSERT INTO mail_accounts (
		user_id, provider, address, display_name, is_default_sender
	) VALUES ($1, 'google', 'owner@example.com', 'Personal', true) RETURNING id::text`, fixture.userID).Scan(&fixture.accountID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO conversations (
		user_id, kind, display_name, primary_mail_account_id, display_address, initials, color, preview, participant_key
	) VALUES ($1, 'person', 'Alex Example', $2, 'alex@example.com', 'AE', '#5f6f78', 'Second body', 'alex@example.com') RETURNING id::text`,
		fixture.userID, fixture.accountID).Scan(&fixture.conversationID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO threads (
		conversation_id, mail_account_id, provider_thread_id, subject, normalized_subject
	) VALUES ($1, $2, 'provider-thread-1', 'Project status', 'project status') RETURNING id::text`,
		fixture.conversationID, fixture.accountID).Scan(&fixture.threadID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO messages (
		thread_id, mail_account_id, provider_message_id, sender_address, recipient_addresses, subject, text_body,
		sent_at, received_at, sender_kind, author_name
	) VALUES ($1, $2, 'provider-message-1', 'alex@example.com', ARRAY['owner@example.com'], 'Project status',
		'First body', now() - interval '1 hour', now() - interval '1 hour', 'them', 'Alex Example') RETURNING id::text`,
		fixture.threadID, fixture.accountID).Scan(&fixture.firstMessageID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO messages (
		thread_id, mail_account_id, provider_message_id, sender_address, recipient_addresses, subject, text_body,
		sent_at, received_at, sender_kind, author_name, read_state
	) VALUES ($1, $2, 'provider-message-2', 'alex@example.com', ARRAY['owner@example.com'], 'Project status',
		'Second body with search phrase', now(), now(), 'them', 'Alex Example', 'keep')`, fixture.threadID, fixture.accountID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO folder_conversations (folder_id, conversation_id, assignment)
		SELECT id, $2, 'include' FROM folders WHERE user_id = $1 AND slug = 'people'`, fixture.userID, fixture.conversationID); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func TestPostgresStoreMailFlow(t *testing.T) {
	fixture := newPostgresFixture(t)
	ctx := context.Background()
	accounts, err := fixture.store.Accounts(ctx, fixture.userID)
	if err != nil || len(accounts) != 1 || accounts[0].ID != fixture.accountID {
		t.Fatalf("accounts are %#v, error is %v", accounts, err)
	}
	folders, err := fixture.store.Folders(ctx, fixture.userID, "all")
	if err != nil || len(folders) != 11 {
		t.Fatalf("got %d system folders, error is %v", len(folders), err)
	}
	if folders[0].ID != "all" || folders[0].UnreadCount != 2 || folders[1].ID != "unread" || folders[1].UnreadCount != 2 {
		t.Fatalf("folder unread counts are %#v", folders[:2])
	}
	folderMessageIDs, err := fixture.store.MessageIDs(ctx, fixture.userID, MessageSelection{FolderID: "all", AccountID: fixture.accountID, UnreadOnly: true})
	if err != nil || len(folderMessageIDs) != 2 {
		t.Fatalf("folder message identifiers are %#v, error is %v", folderMessageIDs, err)
	}
	selectedMessageIDs, err := fixture.store.MessageIDs(ctx, fixture.userID, MessageSelection{ConversationIDs: []string{fixture.conversationID}})
	if err != nil || len(selectedMessageIDs) != 2 {
		t.Fatalf("selected message identifiers are %#v, error is %v", selectedMessageIDs, err)
	}
	summaries, err := fixture.store.Conversations(ctx, fixture.userID, "everything", "all", "search phrase")
	if err != nil || len(summaries) != 1 || summaries[0].Messages != nil || summaries[0].Unread != 2 {
		t.Fatalf("summaries are %#v, error is %v", summaries, err)
	}
	if _, err := fixture.store.pool.Exec(ctx, `INSERT INTO attachments (message_id, provider_attachment_id, file_name, content_type, byte_size)
		VALUES ($1, 'provider-attachment-search', 'quarterly-report.pdf', 'application/pdf', 1024)`, fixture.firstMessageID); err != nil {
		t.Fatal(err)
	}
	attachmentMatches, err := fixture.store.Conversations(ctx, fixture.userID, "everything", "all", "quarterly-report")
	if err != nil || len(attachmentMatches) != 1 || attachmentMatches[0].ID != fixture.conversationID || attachmentMatches[0].Messages != nil {
		t.Fatalf("attachment search results are %#v, error is %v", attachmentMatches, err)
	}
	detail, err := fixture.store.Conversation(ctx, fixture.userID, fixture.conversationID)
	if err != nil || len(detail.Messages) != 2 || detail.Messages[0].ProviderThreadID != "provider-thread-1" {
		t.Fatalf("conversation is %#v, error is %v", detail, err)
	}
	custom, err := fixture.store.CreateFolder(ctx, fixture.userID, "Projects", "folder", []FolderRule{{Field: "sender_domain", Value: "example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	ruleMatches, err := fixture.store.Conversations(ctx, fixture.userID, custom.ID, "all", "")
	if err != nil || len(ruleMatches) != 1 || ruleMatches[0].ID != fixture.conversationID {
		t.Fatalf("folder rule matches are %#v, error is %v", ruleMatches, err)
	}
	custom, err = fixture.store.UpdateFolder(ctx, fixture.userID, custom.ID, "Client projects", "work", []FolderRule{{Field: "sender_domain", Value: "other.example"}})
	if err != nil || custom.Name != "Client projects" || custom.Icon != "work" {
		t.Fatalf("updated folder is %#v, error is %v", custom, err)
	}
	ruleMatches, err = fixture.store.Conversations(ctx, fixture.userID, custom.ID, "all", "")
	if err != nil || len(ruleMatches) != 0 {
		t.Fatalf("updated folder rule matches are %#v, error is %v", ruleMatches, err)
	}
	custom, err = fixture.store.UpdateFolder(ctx, fixture.userID, custom.ID, "Projects", "folder", []FolderRule{{Field: "sender_domain", Value: "example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	excluded, err := fixture.store.CreateFolder(ctx, fixture.userID, "Excluded", "folder", []FolderRule{
		{Field: "sender_domain", Value: "example.com"}, {Field: "sender", Value: "alex@example.com", Exclude: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	excludedMatches, err := fixture.store.Conversations(ctx, fixture.userID, excluded.ID, "all", "")
	if err != nil || len(excludedMatches) != 0 {
		t.Fatalf("excluded folder matches are %#v, error is %v", excludedMatches, err)
	}
	pinned := true
	folderIDs := []string{"people", custom.ID, excluded.ID}
	updated, err := fixture.store.PatchConversation(ctx, fixture.userID, fixture.conversationID, ConversationPatch{Pinned: &pinned, FolderIDs: &folderIDs})
	if err != nil || !updated.Pinned || !contains(updated.PinnedFolders, "all") || !contains(updated.Folders, custom.ID) {
		t.Fatalf("updated conversation is %#v, error is %v", updated, err)
	}
	updated, err = fixture.store.PatchConversation(ctx, fixture.userID, fixture.conversationID, ConversationPatch{Pinned: &pinned, PinFolder: custom.ID})
	if err != nil || !contains(updated.PinnedFolders, custom.ID) {
		t.Fatalf("custom folder pins are %#v, error is %v", updated.PinnedFolders, err)
	}
	unpinned := false
	updated, err = fixture.store.PatchConversation(ctx, fixture.userID, fixture.conversationID, ConversationPatch{Pinned: &unpinned, PinFolder: "all"})
	if err != nil || !updated.Pinned || contains(updated.PinnedFolders, "all") || !contains(updated.PinnedFolders, custom.ID) {
		t.Fatalf("remaining folder pins are %#v, error is %v", updated.PinnedFolders, err)
	}
	customMatches, err := fixture.store.Conversations(ctx, fixture.userID, custom.ID, "all", "")
	if err != nil || len(customMatches) != 1 || !customMatches[0].Pinned {
		t.Fatalf("custom pinned conversations are %#v, error is %v", customMatches, err)
	}
	manualMatches, err := fixture.store.Conversations(ctx, fixture.userID, excluded.ID, "all", "")
	if err != nil || len(manualMatches) != 1 {
		t.Fatalf("manual folder matches are %#v, error is %v", manualMatches, err)
	}
	folderIDs = []string{"people"}
	updated, err = fixture.store.PatchConversation(ctx, fixture.userID, fixture.conversationID, ConversationPatch{FolderIDs: &folderIDs})
	if err != nil || contains(updated.Folders, custom.ID) || contains(updated.Folders, excluded.ID) {
		t.Fatalf("removed conversation folders are %#v, error is %v", updated.Folders, err)
	}
	manualMatches, err = fixture.store.Conversations(ctx, fixture.userID, custom.ID, "all", "")
	if err != nil || len(manualMatches) != 0 {
		t.Fatalf("manual folder exclusion matches are %#v, error is %v", manualMatches, err)
	}
	var assignment, source string
	if err := fixture.store.pool.QueryRow(ctx, `SELECT fc.assignment, fc.source FROM folder_conversations fc
		JOIN folders f ON f.id = fc.folder_id WHERE f.id::text = $1 AND fc.conversation_id = $2`,
		custom.ID, fixture.conversationID).Scan(&assignment, &source); err != nil || assignment != "exclude" || source != "manual" {
		t.Fatalf("manual folder override is %q/%q, error is %v", assignment, source, err)
	}
	message, err := fixture.store.SetReadState(ctx, fixture.userID, fixture.firstMessageID, "read")
	if err != nil || message.ReadState != "read" {
		t.Fatalf("message is %#v, error is %v", message, err)
	}
	draft, err := fixture.store.SaveDraft(ctx, fixture.userID, fixture.conversationID, Draft{
		AccountID: fixture.accountID, ThreadID: fixture.threadID, Recipients: []Recipient{{Address: "alex@example.com"}}, CC: []Recipient{{Address: "manager@example.com"}},
		Subject: "Project status", Body: "Draft body", HTML: "<p>Draft <strong>body</strong></p>",
	})
	if err != nil || draft.ConversationID != fixture.conversationID {
		t.Fatalf("draft is %#v, error is %v", draft, err)
	}
	draftedConversation, err := fixture.store.Conversation(ctx, fixture.userID, fixture.conversationID)
	if err != nil || draftedConversation.DraftHTML != "<p>Draft <strong>body</strong></p>" || draftedConversation.DraftAccount != fixture.accountID ||
		draftedConversation.DraftThread != fixture.threadID || len(draftedConversation.DraftRecipients) != 1 || draftedConversation.DraftRecipients[0] != "alex@example.com" ||
		len(draftedConversation.DraftCC) != 1 || draftedConversation.DraftCC[0] != "manager@example.com" || draftedConversation.DraftSubject != "Project status" {
		t.Fatalf("drafted conversation is %#v, error is %v", draftedConversation, err)
	}
	standalone, err := fixture.store.SaveStandaloneDraft(ctx, fixture.userID, Draft{AccountID: fixture.accountID,
		Recipients: []Recipient{{Address: "new@example.com"}}, Subject: "New contact", Body: "Hello"})
	if err != nil || standalone.ID == "" {
		t.Fatalf("standalone draft is %#v, error is %v", standalone, err)
	}
	standalone, err = fixture.store.StandaloneDraft(ctx, fixture.userID)
	if err != nil || standalone.Subject != "New contact" || len(standalone.Recipients) != 1 || standalone.Recipients[0].Address != "new@example.com" {
		t.Fatalf("loaded standalone draft is %#v, error is %v", standalone, err)
	}
	account, err := fixture.store.SetAccountSignature(ctx, fixture.userID, fixture.accountID, "Emma Laine", `<strong>Emma Laine</strong><script>bad()</script>`)
	if err != nil || account.Signature != "Emma Laine" || strings.Contains(account.SignatureHTML, "script") {
		t.Fatalf("signed account is %#v, error is %v", account, err)
	}
	reply, err := fixture.store.CreateOutgoing(ctx, fixture.userID, OutgoingMessage{
		ConversationID: fixture.conversationID, ThreadID: fixture.threadID, ReplyToID: "provider-message-1",
		AccountID: fixture.accountID, Recipients: []Recipient{{Address: "alex@example.com"}}, Subject: "Project status", Body: "Reply body",
	})
	if err != nil || reply.Message.Delivery != "waiting" || reply.Message.ThreadID != fixture.threadID ||
		!strings.Contains(strings.Join(reply.Message.Body, "\n"), "-- \nEmma Laine") {
		t.Fatalf("reply is %#v, error is %v", reply, err)
	}
	if reply.OutboxID == "" || reply.SendAt.Sub(reply.QueuedAt) != outboxUndoWindow {
		t.Fatalf("reply queue data is %#v", reply)
	}
	if err := fixture.store.CancelOutgoing(ctx, fixture.userID, reply.OutboxID); err != nil {
		t.Fatal(err)
	}
	var canceledState string
	if err := fixture.store.pool.QueryRow(ctx, `SELECT state FROM outbox WHERE id = $1`, reply.OutboxID).Scan(&canceledState); err != nil {
		t.Fatal(err)
	}
	if canceledState != "canceled" {
		t.Fatalf("outbox state is %q", canceledState)
	}
	var canceledMessageCount int
	if err := fixture.store.pool.QueryRow(ctx, `SELECT count(*) FROM messages WHERE id = $1`, reply.Message.ID).Scan(&canceledMessageCount); err != nil {
		t.Fatal(err)
	}
	if canceledMessageCount != 0 {
		t.Fatalf("canceled message count is %d", canceledMessageCount)
	}
	var canceledDraft string
	if err := fixture.store.pool.QueryRow(ctx, `SELECT text_body FROM drafts WHERE user_id = $1 AND conversation_id = $2`,
		fixture.userID, fixture.conversationID).Scan(&canceledDraft); err != nil || canceledDraft != "Reply body" {
		t.Fatalf("canceled draft is %q, error is %v", canceledDraft, err)
	}
	reused, err := fixture.store.CreateOutgoing(ctx, fixture.userID, OutgoingMessage{
		AccountID: fixture.accountID, Recipients: []Recipient{{Name: "Alex Example", Address: "alex@example.com"}},
		Subject: "New topic", Body: "Reused conversation body",
	})
	if err != nil || reused.ConversationID != fixture.conversationID {
		t.Fatalf("reused conversation result is %#v, error is %v", reused, err)
	}
	if err := fixture.store.CancelOutgoing(ctx, fixture.userID, reused.OutboxID); err != nil {
		t.Fatal(err)
	}
	reusedConversation, err := fixture.store.Conversation(ctx, fixture.userID, fixture.conversationID)
	if err != nil || reusedConversation.Draft != "Reused conversation body" || reusedConversation.DraftThread != "" {
		t.Fatalf("canceled reused conversation is %#v, error is %v", reusedConversation, err)
	}
	group, err := fixture.store.CreateOutgoing(ctx, fixture.userID, OutgoingMessage{
		AccountID: fixture.accountID, Recipients: []Recipient{{Name: "Sam", Address: "sam@example.com"}},
		CC: []Recipient{{Name: "Lee", Address: "lee@example.com"}}, BCC: []Recipient{{Name: "Pat", Address: "pat@example.com"}},
		Subject: "New project", Body: "Group body", HTML: "<p>Group <strong>body</strong></p>",
	})
	if err != nil || group.ConversationID == "" || group.Message.Delivery != "waiting" {
		t.Fatalf("group message is %#v, error is %v", group, err)
	}
	if len(group.Message.Recipients) != 1 || len(group.Message.CC) != 1 || len(group.Message.BCC) != 1 {
		t.Fatalf("group message envelope is %#v", group.Message)
	}
	var groupDraftCount int
	if err := fixture.store.pool.QueryRow(ctx, `SELECT count(*) FROM drafts WHERE user_id = $1 AND conversation_id = $2
		AND text_body = 'Group body'`, fixture.userID, group.ConversationID).Scan(&groupDraftCount); err != nil {
		t.Fatal(err)
	}
	if groupDraftCount != 1 {
		t.Fatalf("group draft count is %d", groupDraftCount)
	}
	var participantCount int
	if err := fixture.store.pool.QueryRow(ctx, `SELECT count(*) FROM conversation_participants WHERE conversation_id = $1`, group.ConversationID).Scan(&participantCount); err != nil {
		t.Fatal(err)
	}
	if participantCount != 3 {
		t.Fatalf("group has %d participants", participantCount)
	}
	loadedGroup, err := fixture.store.Conversation(ctx, fixture.userID, group.ConversationID)
	if err != nil || len(loadedGroup.Messages) != 1 || len(loadedGroup.Messages[0].Recipients) != 1 ||
		len(loadedGroup.Messages[0].CC) != 1 || len(loadedGroup.Messages[0].BCC) != 1 ||
		!strings.Contains(loadedGroup.Messages[0].HTML, `<div data-kern-section="signature">`) ||
		loadedGroup.Draft != "Group body" || loadedGroup.DraftHTML != "<p>Group <strong>body</strong></p>" {
		t.Fatalf("loaded group is %#v, error is %v", loadedGroup, err)
	}
	if err := fixture.store.CancelOutgoing(ctx, fixture.userID, group.OutboxID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.Conversation(ctx, fixture.userID, group.ConversationID); !errors.Is(err, errNotFound) {
		t.Fatalf("canceled new conversation error is %v", err)
	}
	standalone, err = fixture.store.StandaloneDraft(ctx, fixture.userID)
	if err != nil || standalone.Body != "Group body" || len(standalone.Recipients) != 1 || len(standalone.CC) != 1 || len(standalone.BCC) != 1 {
		t.Fatalf("restored group draft is %#v, error is %v", standalone, err)
	}
	sessionManager := NewPostgresSessionManager(fixture.store.pool)
	credentials, err := sessionManager.Create(ctx, fixture.userID, "Integration browser")
	if err != nil {
		t.Fatal(err)
	}
	found, err := sessionManager.Find(ctx, credentials.Token)
	if err != nil || found.ID != credentials.Session.ID {
		t.Fatalf("found session is %#v, error is %v", found, err)
	}
	if active, err := sessionManager.IsActive(ctx, fixture.userID, found.ID); err != nil || !active {
		t.Fatalf("active session is %v, error is %v", active, err)
	}
	sessions, err := sessionManager.List(ctx, fixture.userID, found.ID)
	if err != nil || len(sessions) != 1 || !sessions[0].Current {
		t.Fatalf("sessions are %#v, error is %v", sessions, err)
	}
	if err := sessionManager.Revoke(ctx, fixture.userID, found.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := sessionManager.Find(ctx, credentials.Token); !errors.Is(err, errNotFound) {
		t.Fatalf("revoked session error is %v", err)
	}
	if active, err := sessionManager.IsActive(ctx, fixture.userID, found.ID); err != nil || active {
		t.Fatalf("revoked session is active: %v, error is %v", active, err)
	}
}

func TestPostgresStoreHidesTrashedConversations(t *testing.T) {
	fixture := newPostgresFixture(t)
	if err := fixture.store.TrashConversations(t.Context(), fixture.userID, []string{fixture.conversationID}); err != nil {
		t.Fatal(err)
	}
	conversations, err := fixture.store.Conversations(t.Context(), fixture.userID, "everything", "all", "")
	if err != nil || len(conversations) != 0 {
		t.Fatalf("visible conversations are %#v, error is %v", conversations, err)
	}
	var trashed int
	if err := fixture.store.pool.QueryRow(t.Context(), `SELECT count(*) FROM messages m JOIN threads t ON t.id = m.thread_id
		WHERE t.conversation_id = $1 AND 'TRASH' = ANY(m.provider_labels)`, fixture.conversationID).Scan(&trashed); err != nil || trashed != 2 {
		t.Fatalf("trashed message count is %d, error is %v", trashed, err)
	}
}

func TestPostgresAccountLifecyclePreservesSharedConversation(t *testing.T) {
	fixture := newPostgresFixture(t)
	ctx := t.Context()
	var secondAccountID, secondThreadID string
	if err := fixture.store.pool.QueryRow(ctx, `INSERT INTO mail_accounts (
		user_id, provider, address, display_name
	) VALUES ($1, 'google', 'second@example.com', 'Second') RETURNING id::text`, fixture.userID).Scan(&secondAccountID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.pool.QueryRow(ctx, `INSERT INTO threads (
		conversation_id, mail_account_id, provider_thread_id, subject, normalized_subject
	) VALUES ($1, $2, 'provider-thread-second', 'Second topic', 'second topic') RETURNING id::text`,
		fixture.conversationID, secondAccountID).Scan(&secondThreadID); err != nil {
		t.Fatal(err)
	}
	if account, err := fixture.store.SetDefaultAccount(ctx, fixture.userID, secondAccountID); err != nil || !account.DefaultSender {
		t.Fatalf("second default account is %#v, error is %v", account, err)
	}
	if _, err := fixture.store.SetDefaultAccount(ctx, fixture.userID, fixture.accountID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.DeleteAccount(ctx, fixture.userID, fixture.accountID); err != nil {
		t.Fatal(err)
	}
	accounts, err := fixture.store.Accounts(ctx, fixture.userID)
	if err != nil || len(accounts) != 1 || accounts[0].ID != secondAccountID || !accounts[0].DefaultSender {
		t.Fatalf("remaining accounts are %#v, error is %v", accounts, err)
	}
	var primaryAccountID string
	if err := fixture.store.pool.QueryRow(ctx, `SELECT primary_mail_account_id::text FROM conversations WHERE id = $1`,
		fixture.conversationID).Scan(&primaryAccountID); err != nil {
		t.Fatal(err)
	}
	if primaryAccountID != secondAccountID {
		t.Fatalf("primary account is %q", primaryAccountID)
	}
	var threadCount int
	if err := fixture.store.pool.QueryRow(ctx, `SELECT count(*) FROM threads WHERE conversation_id = $1 AND id = $2`,
		fixture.conversationID, secondThreadID).Scan(&threadCount); err != nil || threadCount != 1 {
		t.Fatalf("remaining thread count is %d, error is %v", threadCount, err)
	}
	if err := fixture.store.DeleteAccount(ctx, fixture.userID, secondAccountID); !errors.Is(err, errLastAccount) {
		t.Fatalf("last account error is %v", err)
	}
}

func TestPostgresStoreRejectsStaleDraftAndReusesOutgoingSubmission(t *testing.T) {
	fixture := newPostgresFixture(t)
	ctx := t.Context()
	first, err := fixture.store.SaveDraft(ctx, fixture.userID, fixture.conversationID, Draft{
		AccountID: fixture.accountID, ThreadID: fixture.threadID, Recipients: []Recipient{{Address: "alex@example.com"}},
		Subject: "Project status", Body: "First draft",
	})
	if err != nil || first.Revision == "" {
		t.Fatalf("first draft is %#v, error is %v", first, err)
	}
	second, err := fixture.store.SaveDraft(ctx, fixture.userID, fixture.conversationID, Draft{
		AccountID: fixture.accountID, ThreadID: fixture.threadID, Recipients: []Recipient{{Address: "alex@example.com"}},
		Subject: "Project status", Body: "Second draft", Revision: first.Revision,
	})
	if err != nil || second.Revision == first.Revision {
		t.Fatalf("second draft is %#v, error is %v", second, err)
	}
	if _, err := fixture.store.SaveDraft(ctx, fixture.userID, fixture.conversationID, Draft{
		AccountID: fixture.accountID, ThreadID: fixture.threadID, Recipients: []Recipient{{Address: "alex@example.com"}},
		Subject: "Project status", Body: "Stale draft", Revision: first.Revision,
	}); !errors.Is(err, errConflict) {
		t.Fatalf("stale draft error is %v", err)
	}

	outgoing := OutgoingMessage{
		SubmissionID: "submission-fixed-0001", DraftRevision: second.Revision,
		ConversationID: fixture.conversationID, ThreadID: fixture.threadID, AccountID: fixture.accountID,
		Recipients: []Recipient{{Address: "alex@example.com"}}, Subject: "Project status", Body: "Second draft",
	}
	queued, err := fixture.store.CreateOutgoing(ctx, fixture.userID, outgoing)
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := fixture.store.CreateOutgoing(ctx, fixture.userID, outgoing)
	if err != nil || repeated.OutboxID != queued.OutboxID || repeated.Message.ID != queued.Message.ID {
		t.Fatalf("repeated result is %#v, first is %#v, error is %v", repeated, queued, err)
	}
	outgoing.Body = "Different request"
	if _, err := fixture.store.CreateOutgoing(ctx, fixture.userID, outgoing); !errors.Is(err, errConflict) {
		t.Fatalf("changed repeated submission error is %v", err)
	}
}
