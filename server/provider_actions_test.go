package main

import (
	"context"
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
	modifications []providerModification
}

func (provider *recordingProvider) ModifyMessages(_ context.Context, accountID string, messages, add, remove []string) error {
	provider.modifications = append(provider.modifications, providerModification{accountID: accountID,
		messages: append([]string(nil), messages...), add: append([]string(nil), add...), remove: append([]string(nil), remove...)})
	return nil
}

func TestProviderActionsUpdateGmailLabels(t *testing.T) {
	fixture := newPostgresFixture(t)
	provider := &recordingProvider{}
	actions := NewProviderActions(fixture.store.pool, provider)
	if err := actions.SetReadState(t.Context(), fixture.userID, fixture.firstMessageID, "read"); err != nil {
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
	if !containsString(provider.modifications[0].remove, "UNREAD") ||
		!containsString(provider.modifications[1].remove, "INBOX") ||
		!containsString(provider.modifications[2].add, "SPAM") || !containsString(provider.modifications[2].remove, "INBOX") {
		t.Fatalf("provider modifications are %#v", provider.modifications)
	}
}
