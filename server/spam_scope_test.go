package main

import "testing"

func TestMixedConversationKeepsSpamSeparate(t *testing.T) {
	f := newPostgresFixture(t)
	ctx := t.Context()
	if _, err := f.store.pool.Exec(ctx, `UPDATE messages SET provider_labels = ARRAY['INBOX'], text_body = 'Important mail'
		WHERE thread_id = $1`, f.threadID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.pool.Exec(ctx, `UPDATE messages SET provider_labels = ARRAY['SPAM'], text_body = 'Junk mail'
		WHERE id = $1`, f.firstMessageID); err != nil {
		t.Fatal(err)
	}
	tx, err := f.store.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := refreshConversationState(ctx, tx, f.userID, f.conversationID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"all", "spam"} {
		items, err := f.store.Conversations(ctx, f.userID, folder, "all", "")
		if err != nil || len(items) != 1 {
			t.Fatalf("%s list: count=%d, error=%v", folder, len(items), err)
		}
		want := "Important mail"
		if folder == "spam" {
			want = "Junk mail"
		}
		if items[0].Preview != want {
			t.Fatalf("%s preview crossed the folder boundary", folder)
		}
		detail, err := f.store.Conversation(ctx, f.userID, f.conversationID, PageRequest{Folder: folder})
		if err != nil || len(detail.Messages) != 1 || detail.Messages[0].Body[0] != want {
			t.Fatalf("%s detail crossed the folder boundary: %v", folder, err)
		}
	}
	if _, err := f.store.pool.Exec(ctx, `UPDATE conversations SET spam = true WHERE id = $1`, f.conversationID); err != nil {
		t.Fatal(err)
	}
	correction, err := migrationFS.ReadFile("migrations/022_mixed_spam_conversations.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.pool.Exec(ctx, string(correction)); err != nil {
		t.Fatal(err)
	}
	items, err := f.store.Conversations(ctx, f.userID, "all", "all", "")
	if err != nil || len(items) != 1 {
		t.Fatal("migration did not restore normal mail")
	}
}
