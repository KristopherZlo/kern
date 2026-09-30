package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/mail"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	errNotFound        = errors.New("not found")
	errInvalid         = errors.New("invalid input")
	errLastAccount     = errors.New("last email account")
	errNotConfigured   = errors.New("not configured")
	errConflict        = errors.New("conflict")
	errPendingDelivery = errors.New("pending delivery")
)

const outboxUndoWindow = 10 * time.Second

func outgoingUndoWindow(seconds int) (time.Duration, error) {
	if seconds == 0 {
		return outboxUndoWindow, nil
	}
	if seconds != 5 && seconds != 10 && seconds != 30 && seconds != 60 {
		return 0, errInvalid
	}
	return time.Duration(seconds) * time.Second, nil
}

const (
	maxOutgoingAttachments    = 10
	maxOutgoingAttachmentSize = 18 << 20
)

type Store interface {
	Accounts(context.Context, string) ([]Account, error)
	SetDefaultAccount(context.Context, string, string) (Account, error)
	SetAccountSignature(context.Context, string, string, string, string) (Account, error)
	DeleteAccount(context.Context, string, string) error
	Folders(context.Context, string, string) ([]Folder, error)
	CreateFolder(context.Context, string, string, string, []FolderRule) (Folder, error)
	UpdateFolder(context.Context, string, string, string, string, []FolderRule) (Folder, error)
	Conversations(context.Context, string, string, string, string, ...PageRequest) ([]Conversation, error)
	Conversation(context.Context, string, string, ...PageRequest) (Conversation, error)
	PatchConversation(context.Context, string, string, ConversationPatch) (Conversation, error)
	TrashConversations(context.Context, string, []string) error
	MessageIDs(context.Context, string, MessageSelection) ([]string, error)
	SetReadState(context.Context, string, string, string) (Message, error)
	CreateAttachmentUpload(context.Context, string, string, string, []byte, bool) (Attachment, error)
	SaveDraft(context.Context, string, string, Draft) (Draft, error)
	StandaloneDraft(context.Context, string) (Draft, error)
	SaveStandaloneDraft(context.Context, string, Draft) (Draft, error)
	CreateOutgoing(context.Context, string, OutgoingMessage) (OutgoingResult, error)
	CancelOutgoing(context.Context, string, string) error
	Subscribe(string) (<-chan Event, func())
}

type MemoryStore struct {
	mu            sync.RWMutex
	accounts      []Account
	folders       []Folder
	conversations []Conversation
	drafts        map[string]Draft
	uploads       map[string]memoryAttachmentUpload
	outbox        map[string]memoryOutbox
	subscribers   map[chan Event]string
}

func NewMemoryStore() *MemoryStore {
	now := time.Now().UTC()
	return &MemoryStore{
		accounts: []Account{
			{ID: "gmail", Name: "Personal Gmail", Address: "emma.laine@gmail.com", Provider: "google", DefaultSender: true},
			{ID: "school", Name: "VAMK School", Address: "e2200123@edu.vamk.fi", Provider: "google"},
		},
		folders: []Folder{
			{ID: "all", Name: "All mail", Icon: "inbox", Order: 0, System: true},
			{ID: "unread", Name: "Unread", Icon: "mail", Order: 1, System: true},
			{ID: "important", Name: "Important", Icon: "star", Order: 2, System: true, Rules: defaultFolderRules("important")},
			{ID: "people", Name: "People", Icon: "person", Order: 3, System: true, Rules: defaultFolderRules("people")},
			{ID: "work", Name: "Work", Icon: "briefcase", Order: 4, System: true},
			{ID: "school", Name: "School", Icon: "school", Order: 5, System: true},
			{ID: "services", Name: "Services", Icon: "service", Order: 6, System: true, Rules: defaultFolderRules("services")},
			{ID: "newsletters", Name: "Newsletters", Icon: "newsletter", Order: 7, System: true, Rules: defaultFolderRules("newsletters")},
			{ID: "receipts", Name: "Receipts", Icon: "receipt", Order: 8, System: true},
			{ID: "archive", Name: "Archive", Icon: "archive", Order: 9, System: true},
			{ID: "spam", Name: "Spam", Icon: "shield", Order: 10, System: true},
		},
		conversations: []Conversation{
			{
				ID: "antti", Name: "Antti Virtanen", Address: "antti.virtanen@edu.vamk.fi", Initials: "AV", Color: "#8d5d49",
				Preview: "Yes. B201. See you tomorrow.", Updated: now.Add(-40 * time.Minute), Pinned: true, PinnedFolders: []string{"all"}, Account: "school", Folders: []string{"people", "school", "important"},
				Messages: []Message{
					{ID: "a1", ProviderID: "gmail-a1", ProviderThreadID: "gmail-thread-tcp", ThreadID: "thread-tcp", Sender: "them", Author: "Antti Virtanen", Address: "antti.virtanen@edu.vamk.fi", Topic: "TCP/IP Course", SentAt: now.Add(-72 * time.Hour), Body: []string{"The first lesson starts at 10:00 tomorrow.", "Room B201. The schedule for the first module is attached."}, ReadState: "read"},
					{ID: "a2", ProviderID: "gmail-a2", ProviderThreadID: "gmail-thread-tcp", ThreadID: "thread-tcp", Sender: "you", Author: "You", Address: "e2200123@edu.vamk.fi", Topic: "TCP/IP Course", SentAt: now.Add(-71 * time.Hour), Body: []string{"Thank you. Is room B201 in the main building?"}, Delivery: "sent"},
					{ID: "a3", ProviderID: "gmail-a3", ProviderThreadID: "gmail-thread-tcp", ThreadID: "thread-tcp", Sender: "them", Author: "Antti Virtanen", Address: "antti.virtanen@edu.vamk.fi", Topic: "TCP/IP Course", SentAt: now.Add(-40 * time.Minute), Body: []string{"Yes. B201. See you tomorrow."}, ReadState: "read"},
				},
			},
			{
				ID: "kela", Name: "Kela", Address: "no-reply@kela.fi", Initials: "K", Color: "#526754",
				Preview: "A new decision is available in OmaKela", Updated: now.Add(-8 * time.Hour), Pinned: true, PinnedFolders: []string{"all"}, Account: "gmail", Folders: []string{"services", "important"},
				Messages: []Message{
					{ID: "k1", ProviderID: "gmail-k1", ProviderThreadID: "gmail-thread-decision", ThreadID: "thread-decision", Sender: "them", Author: "Kela", Address: "no-reply@kela.fi", Topic: "Decision available in OmaKela", SentAt: now.Add(-8 * time.Hour), Body: []string{"A new decision is available in OmaKela.", "Sign in to OmaKela to read the decision."}, ReadState: "unread"},
					{ID: "k2", ProviderID: "gmail-k2", ProviderThreadID: "gmail-thread-application", ThreadID: "thread-application", Sender: "them", Author: "Kela", Address: "no-reply@kela.fi", Topic: "Application received", SentAt: now.Add(-7 * time.Hour), Body: []string{"We have received your application."}, ReadState: "keep"},
				},
			},
		},
		drafts:      make(map[string]Draft),
		uploads:     make(map[string]memoryAttachmentUpload),
		outbox:      make(map[string]memoryOutbox),
		subscribers: make(map[chan Event]string),
	}
}

func defaultFolderRules(folderID string) []FolderRule {
	switch folderID {
	case "important":
		return []FolderRule{{Field: "important", Value: "true"}}
	case "people":
		return []FolderRule{{Field: "automated", Value: "false"}}
	case "services":
		return []FolderRule{{Field: "automated", Value: "true"}, {Field: "message_category", Value: "updates"}}
	case "newsletters":
		return []FolderRule{{Field: "message_category", Value: "promotions"}}
	default:
		return nil
	}
}

type memoryOutbox struct {
	UserID              string
	ConversationID      string
	MessageID           string
	SendAt              time.Time
	CreatedConversation bool
	SubmissionID        string
	Fingerprint         [sha256.Size]byte
	Result              OutgoingResult
	Canceled            bool
}

type memoryAttachmentUpload struct {
	UserID     string
	Attachment Attachment
	Data       []byte
	ExpiresAt  time.Time
}

func (s *MemoryStore) CreateAttachmentUpload(_ context.Context, userID, name, contentType string, data []byte, inline bool) (Attachment, error) {
	name = strings.TrimSpace(name)
	contentType = strings.TrimSpace(contentType)
	if userID == "" || !validAttachmentUpload(name, contentType, data) || inline && !strings.HasPrefix(strings.ToLower(contentType), "image/") {
		return Attachment{}, errInvalid
	}
	attachment := Attachment{ID: newID("upload"), Name: name, Size: int64(len(data)), Type: contentType, Inline: inline}
	if inline {
		attachment.ContentID = "kern-" + attachment.ID
	}
	s.mu.Lock()
	s.uploads[attachment.ID] = memoryAttachmentUpload{UserID: userID, Attachment: attachment,
		Data: append([]byte(nil), data...), ExpiresAt: time.Now().UTC().Add(24 * time.Hour)}
	s.mu.Unlock()
	return attachment, nil
}

func (s *MemoryStore) attachmentMetadata(userID string, ids []string) ([]Attachment, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.attachmentMetadataForUserLocked(userID, ids)
}

func (s *MemoryStore) attachmentMetadataForUserLocked(userID string, ids []string) ([]Attachment, error) {
	if !validAttachmentIDs(ids) {
		return nil, errInvalid
	}
	attachments := make([]Attachment, 0, len(ids))
	var total int64
	for _, id := range ids {
		upload, ok := s.uploads[id]
		if !ok || upload.UserID != userID || !time.Now().UTC().Before(upload.ExpiresAt) {
			return nil, errInvalid
		}
		total += upload.Attachment.Size
		if total > maxOutgoingAttachmentSize {
			return nil, errInvalid
		}
		attachments = append(attachments, upload.Attachment)
	}
	return attachments, nil
}

func (s *MemoryStore) Accounts(_ context.Context, _ string) ([]Account, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]Account(nil), s.accounts...), nil
}

func (s *MemoryStore) SetDefaultAccount(_ context.Context, userID, accountID string) (Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	index := -1
	for accountIndex := range s.accounts {
		if s.accounts[accountIndex].ID == accountID {
			index = accountIndex
			break
		}
	}
	if index < 0 {
		return Account{}, errNotFound
	}
	for accountIndex := range s.accounts {
		s.accounts[accountIndex].DefaultSender = accountIndex == index
	}
	s.publishLocked(userID, Event{Type: "account.updated", ID: accountID})
	return s.accounts[index], nil
}

func (s *MemoryStore) SetAccountSignature(_ context.Context, userID, accountID, signature, signatureHTML string) (Account, error) {
	signature, signatureHTML, err := normalizeAccountSignature(signature, signatureHTML)
	if err != nil {
		return Account{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for index := range s.accounts {
		if s.accounts[index].ID != accountID {
			continue
		}
		s.accounts[index].Signature = signature
		s.accounts[index].SignatureHTML = signatureHTML
		s.publishLocked(userID, Event{Type: "account.updated", ID: accountID})
		return s.accounts[index], nil
	}
	return Account{}, errNotFound
}

func (s *MemoryStore) DeleteAccount(_ context.Context, userID, accountID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	index := -1
	wasDefault := false
	for accountIndex := range s.accounts {
		if s.accounts[accountIndex].ID == accountID {
			index = accountIndex
			wasDefault = s.accounts[accountIndex].DefaultSender
			break
		}
	}
	if index < 0 {
		return errNotFound
	}
	if len(s.accounts) <= 1 {
		return errLastAccount
	}
	s.accounts = append(s.accounts[:index], s.accounts[index+1:]...)
	if wasDefault {
		s.accounts[0].DefaultSender = true
	}
	s.conversations = slices.DeleteFunc(s.conversations, func(conversation Conversation) bool { return conversation.Account == accountID })
	s.publishLocked(userID, Event{Type: "account.deleted", ID: accountID})
	return nil
}

func (s *MemoryStore) Folders(_ context.Context, _, accountID string) ([]Folder, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := append([]Folder(nil), s.folders...)
	for index := range result {
		for _, conversation := range s.conversations {
			if accountID != "" && accountID != "all" && conversation.Account != accountID || !conversationInFolder(conversation, result[index].ID) {
				continue
			}
			result[index].UnreadCount += unreadMessageCount(conversation.Messages)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Order < result[j].Order })
	return result, nil
}

func (s *MemoryStore) CreateFolder(_ context.Context, userID, name, icon string, rules []FolderRule) (Folder, error) {
	name = strings.TrimSpace(name)
	icon = strings.TrimSpace(icon)
	if name == "" || len(name) > 60 || icon == "" {
		return Folder{}, errInvalid
	}
	for _, rule := range rules {
		if !validFolderRule(rule) {
			return Folder{}, errInvalid
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, folder := range s.folders {
		if strings.EqualFold(folder.Name, name) {
			return Folder{}, fmt.Errorf("%w: folder name already exists", errInvalid)
		}
	}
	folder := Folder{ID: newID("folder"), Name: name, Icon: icon, Order: len(s.folders), Rules: rules}
	s.folders = append(s.folders, folder)
	s.publishLocked(userID, Event{Type: "folder.created", ID: folder.ID})
	return folder, nil
}

func (s *MemoryStore) UpdateFolder(_ context.Context, userID, folderID, name, icon string, rules []FolderRule) (Folder, error) {
	name = strings.TrimSpace(name)
	icon = strings.TrimSpace(icon)
	if name == "" || len(name) > 60 || icon == "" {
		return Folder{}, errInvalid
	}
	for _, rule := range rules {
		if !validFolderRule(rule) {
			return Folder{}, errInvalid
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for index := range s.folders {
		folder := &s.folders[index]
		if folder.ID != folderID {
			continue
		}
		if folder.System && contains([]string{"all", "unread", "archive", "spam"}, folder.ID) {
			return Folder{}, errInvalid
		}
		if !folder.System {
			for otherIndex := range s.folders {
				if otherIndex != index && strings.EqualFold(s.folders[otherIndex].Name, name) {
					return Folder{}, fmt.Errorf("%w: folder name already exists", errInvalid)
				}
			}
			folder.Name, folder.Icon = name, icon
		}
		folder.Rules = append([]FolderRule(nil), rules...)
		s.publishLocked(userID, Event{Type: "folder.updated", ID: folderID})
		return *folder, nil
	}
	return Folder{}, errNotFound
}

func validFolderRule(rule FolderRule) bool {
	allowed := map[string]bool{
		"account": true, "sender": true, "sender_domain": true, "recipient": true,
		"unread": true, "important": true, "starred": true, "has_attachment": true,
		"provider_label": true, "message_category": true, "automated": true,
	}
	return allowed[rule.Field] && strings.TrimSpace(rule.Value) != ""
}

func (s *MemoryStore) Conversations(_ context.Context, userID string, folderID, accountID, query string, options ...PageRequest) ([]Conversation, error) {
	page := pageOptions(options)
	s.mu.RLock()
	defer s.mu.RUnlock()
	query = strings.ToLower(strings.TrimSpace(query))
	pinFolder := folderID
	if pinFolder == "" || pinFolder == "everything" {
		pinFolder = "all"
	}
	result := make([]Conversation, 0, len(s.conversations))
	for _, conversation := range s.conversations {
		if accountID != "" && accountID != "all" && conversation.Account != accountID {
			continue
		}
		if !conversationInFolder(conversation, folderID) {
			continue
		}
		if query != "" && !conversationMatches(conversation, query) {
			continue
		}
		clone := cloneConversation(conversation)
		clone.Pinned = contains(clone.PinnedFolders, pinFolder)
		if page.Before.ID != "" {
			pastCursor := beforeCursor(clone.Updated, clone.ID, page.Before)
			if page.Order == "oldest" {
				pastCursor = afterCursor(clone.Updated, clone.ID, page.Before)
			} else if page.Order == "pinned" {
				pastCursor = clone.Pinned != page.Before.Pinned && !clone.Pinned || clone.Pinned == page.Before.Pinned && pastCursor
			}
			if !pastCursor {
				continue
			}
		}
		clone.Unread = unreadMessageCount(clone.Messages)
		clone.Messages = nil
		if draft, ok := s.drafts[conversation.ID]; ok {
			attachments, _ := s.attachmentMetadataForUserLocked(userID, draft.AttachmentIDs)
			applyDraft(&clone, draft, attachments)
		}
		result = append(result, clone)
	}
	sort.SliceStable(result, func(i, j int) bool {
		if page.Order == "pinned" && result[i].Pinned != result[j].Pinned {
			return result[i].Pinned
		}
		if page.Order == "oldest" {
			return result[i].Updated.Before(result[j].Updated) || result[i].Updated.Equal(result[j].Updated) && result[i].ID < result[j].ID
		}
		return result[i].Updated.After(result[j].Updated) || result[i].Updated.Equal(result[j].Updated) && result[i].ID > result[j].ID
	})
	return result[:min(len(result), page.Limit+1)], nil
}

func conversationInFolder(conversation Conversation, folderID string) bool {
	switch folderID {
	case "everything":
		return true
	case "", "all":
		return !conversation.Archived && !conversation.Spam
	case "archive":
		return conversation.Archived && !conversation.Spam
	case "spam":
		return conversation.Spam
	case "unread":
		if conversation.Archived || conversation.Spam {
			return false
		}
		for _, message := range conversation.Messages {
			if message.Sender == "them" && message.ReadState != "read" {
				return true
			}
		}
		return false
	default:
		return !conversation.Archived && !conversation.Spam && contains(conversation.Folders, folderID)
	}
}

func conversationMatches(conversation Conversation, query string) bool {
	if strings.Contains(strings.ToLower(conversation.Name+" "+conversation.Address+" "+conversation.Preview), query) {
		return true
	}
	for _, message := range conversation.Messages {
		if strings.Contains(strings.ToLower(message.Topic+" "+strings.Join(message.Body, " ")), query) {
			return true
		}
		for _, attachment := range message.Attachments {
			if strings.Contains(strings.ToLower(attachment.Name), query) {
				return true
			}
		}
	}
	return false
}

func (s *MemoryStore) Conversation(_ context.Context, userID string, id string, options ...PageRequest) (Conversation, error) {
	page := pageOptions(options)
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, conversation := range s.conversations {
		if conversation.ID == id {
			clone := cloneConversation(conversation)
			clone.Unread = unreadMessageCount(clone.Messages)
			clone.Messages = slices.DeleteFunc(clone.Messages, func(message Message) bool { return !beforeCursor(message.SentAt, message.ID, page.Before) })
			sort.Slice(clone.Messages, func(i, j int) bool {
				left, right := clone.Messages[i], clone.Messages[j]
				return left.SentAt.Before(right.SentAt) || left.SentAt.Equal(right.SentAt) && left.ID < right.ID
			})
			if len(clone.Messages) > page.Limit {
				clone.Messages = clone.Messages[len(clone.Messages)-page.Limit:]
				first := clone.Messages[0]
				clone.NextCursor = encodeCursor(PageCursor{ID: first.ID, At: first.SentAt})
			}
			if draft, ok := s.drafts[id]; ok {
				attachments, _ := s.attachmentMetadataForUserLocked(userID, draft.AttachmentIDs)
				applyDraft(&clone, draft, attachments)
			}
			return clone, nil
		}
	}
	return Conversation{}, errNotFound
}

func applyDraft(conversation *Conversation, draft Draft, attachments []Attachment) {
	conversation.Draft = draft.Body
	conversation.DraftHTML = draft.HTML
	conversation.DraftAttachments = attachments
	conversation.DraftAccount = draft.AccountID
	conversation.DraftRecipients = recipientAddresses(draft.Recipients)
	conversation.DraftCC = recipientAddresses(draft.CC)
	conversation.DraftBCC = recipientAddresses(draft.BCC)
	conversation.DraftSubject = draft.Subject
	conversation.DraftThread = draft.ThreadID
	conversation.DraftRevision = draft.Revision
}

func unreadMessageCount(messages []Message) int {
	count := 0
	for _, message := range messages {
		if message.Sender == "them" && message.ReadState != "read" {
			count++
		}
	}
	return count
}

type ConversationPatch struct {
	Pinned    *bool     `json:"pinned"`
	PinFolder string    `json:"pinFolderId"`
	Muted     *bool     `json:"muted"`
	Archived  *bool     `json:"archived"`
	Spam      *bool     `json:"spam"`
	FolderIDs *[]string `json:"folderIds"`
}

type MessageSelection struct {
	FolderID        string
	AccountID       string
	ConversationIDs []string
	UnreadOnly      bool
}

func (s *MemoryStore) MessageIDs(_ context.Context, _ string, selection MessageSelection) ([]string, error) {
	if len(selection.ConversationIDs) > 100 {
		return nil, errInvalid
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	selected := make(map[string]bool, len(selection.ConversationIDs))
	for _, id := range selection.ConversationIDs {
		if id == "" || selected[id] {
			return nil, errInvalid
		}
		selected[id] = true
	}
	if len(selected) > 0 {
		for id := range selected {
			if !slices.ContainsFunc(s.conversations, func(conversation Conversation) bool { return conversation.ID == id }) {
				return nil, errNotFound
			}
		}
	}
	ids := make([]string, 0)
	for _, conversation := range s.conversations {
		if len(selected) > 0 && !selected[conversation.ID] {
			continue
		}
		if len(selected) == 0 && !memoryConversationInFolder(conversation, selection.FolderID, selection.AccountID) {
			continue
		}
		for _, message := range conversation.Messages {
			if message.Sender == "them" && (!selection.UnreadOnly || message.ReadState != "read") {
				ids = append(ids, message.ID)
			}
		}
	}
	return ids, nil
}

func memoryConversationInFolder(conversation Conversation, folderID, accountID string) bool {
	if accountID != "" && accountID != "all" && conversation.Account != accountID {
		return false
	}
	switch folderID {
	case "", "all":
		return !conversation.Archived && !conversation.Spam
	case "everything":
		return true
	case "archive":
		return conversation.Archived && !conversation.Spam
	case "spam":
		return conversation.Spam
	case "unread":
		return !conversation.Archived && !conversation.Spam && unreadMessageCount(conversation.Messages) > 0
	default:
		return !conversation.Archived && !conversation.Spam && slices.Contains(conversation.Folders, folderID)
	}
}

func (s *MemoryStore) TrashConversations(_ context.Context, userID string, ids []string) error {
	if len(ids) == 0 || len(ids) > 100 {
		return errInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	selected := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || selected[id] {
			return errInvalid
		}
		selected[id] = true
	}
	found := 0
	for _, conversation := range s.conversations {
		if selected[conversation.ID] {
			found++
		}
	}
	if found != len(selected) {
		return errNotFound
	}
	for _, queued := range s.outbox {
		if selected[queued.ConversationID] && !queued.Canceled && queued.SendAt.After(time.Now()) {
			return errPendingDelivery
		}
	}
	s.conversations = slices.DeleteFunc(s.conversations, func(conversation Conversation) bool { return selected[conversation.ID] })
	for id := range selected {
		s.publishLocked(userID, Event{Type: "conversation.trashed", ID: id})
	}
	return nil
}

func (s *MemoryStore) PatchConversation(_ context.Context, userID, id string, patch ConversationPatch) (Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var folderIDs []string
	if patch.FolderIDs != nil {
		var ok bool
		folderIDs, ok = s.validConversationFoldersLocked(*patch.FolderIDs)
		if !ok {
			return Conversation{}, errInvalid
		}
	}
	for i := range s.conversations {
		conversation := &s.conversations[i]
		if conversation.ID != id {
			continue
		}
		if patch.Pinned != nil {
			pinFolder := patch.PinFolder
			if pinFolder == "" {
				pinFolder = "all"
			}
			if !s.hasFolderLocked(pinFolder) {
				return Conversation{}, errInvalid
			}
			conversation.PinnedFolders = slices.DeleteFunc(conversation.PinnedFolders, func(folder string) bool { return folder == pinFolder })
			if *patch.Pinned {
				conversation.PinnedFolders = append(conversation.PinnedFolders, pinFolder)
			}
			conversation.Pinned = len(conversation.PinnedFolders) > 0
		}
		if patch.Muted != nil {
			conversation.Muted = *patch.Muted
		}
		if patch.Archived != nil {
			conversation.Archived = *patch.Archived
		}
		if patch.Spam != nil {
			conversation.Spam = *patch.Spam
			if *patch.Spam {
				conversation.Archived = false
			}
		}
		if patch.FolderIDs != nil {
			conversation.Folders = folderIDs
		}
		s.publishLocked(userID, Event{Type: "conversation.updated", ID: id})
		return cloneConversation(*conversation), nil
	}
	return Conversation{}, errNotFound
}

func (s *MemoryStore) hasFolderLocked(folderID string) bool {
	for _, folder := range s.folders {
		if folder.ID == folderID {
			return true
		}
	}
	return false
}

func (s *MemoryStore) validConversationFoldersLocked(folderIDs []string) ([]string, bool) {
	known := make(map[string]bool, len(s.folders))
	for _, folder := range s.folders {
		known[folder.ID] = folder.ID != "all" && folder.ID != "unread" && folder.ID != "archive" && folder.ID != "spam"
	}
	result := make([]string, 0, len(folderIDs))
	seen := make(map[string]bool, len(folderIDs))
	for _, folderID := range folderIDs {
		if !known[folderID] || seen[folderID] {
			return nil, false
		}
		seen[folderID] = true
		result = append(result, folderID)
	}
	return result, true
}

func (s *MemoryStore) SetReadState(_ context.Context, userID, messageID, state string) (Message, error) {
	if state != "unread" && state != "read" && state != "keep" {
		return Message{}, errInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for conversationIndex := range s.conversations {
		for messageIndex := range s.conversations[conversationIndex].Messages {
			message := &s.conversations[conversationIndex].Messages[messageIndex]
			if message.ID != messageID || message.Sender != "them" {
				continue
			}
			message.ReadState = state
			s.publishLocked(userID, Event{Type: "message.read_state_changed", ID: messageID})
			return *message, nil
		}
	}
	return Message{}, errNotFound
}

func (s *MemoryStore) SaveDraft(_ context.Context, userID, conversationID string, draft Draft) (Draft, error) {
	draft.ConversationID = conversationID
	draft.Subject = strings.TrimSpace(draft.Subject)
	draft.Body = strings.TrimSpace(draft.Body)
	draft.HTML = sanitizeEmailHTML(draft.HTML)
	if !s.hasAccount(draft.AccountID) || len(draft.Subject) > 998 || len(draft.Body) > 1_000_000 || len(draft.HTML) > 1_000_000 || !validEnvelope(draft.Recipients, draft.CC, draft.BCC) {
		return Draft{}, errInvalid
	}
	if _, err := s.attachmentMetadata(userID, draft.AttachmentIDs); err != nil {
		return Draft{}, err
	}
	draft.UpdatedAt = time.Now().UTC()
	s.mu.Lock()
	if current, ok := s.drafts[conversationID]; ok && draft.Revision != "" && current.Revision != draft.Revision {
		s.mu.Unlock()
		return Draft{}, errConflict
	}
	draft.Revision = newID("draft")
	s.drafts[conversationID] = draft
	s.publishLocked(userID, Event{Type: "draft.updated", ID: conversationID})
	s.mu.Unlock()
	return draft, nil
}

func (s *MemoryStore) StandaloneDraft(_ context.Context, userID string) (Draft, error) {
	s.mu.RLock()
	draft, ok := s.drafts["standalone:"+userID]
	s.mu.RUnlock()
	if !ok {
		return Draft{}, errNotFound
	}
	attachments, err := s.attachmentMetadata(userID, draft.AttachmentIDs)
	if err != nil {
		return Draft{}, err
	}
	draft.Attachments = attachments
	return draft, nil
}

func (s *MemoryStore) SaveStandaloneDraft(_ context.Context, userID string, draft Draft) (Draft, error) {
	draft.Subject = strings.TrimSpace(draft.Subject)
	draft.Body = strings.TrimSpace(draft.Body)
	draft.HTML = sanitizeEmailHTML(draft.HTML)
	if !s.hasAccount(draft.AccountID) || len(draft.Subject) > 998 || len(draft.Body) > 1_000_000 || len(draft.HTML) > 1_000_000 || !validDraftEnvelope(draft.Recipients, draft.CC, draft.BCC) {
		return Draft{}, errInvalid
	}
	attachments, err := s.attachmentMetadata(userID, draft.AttachmentIDs)
	if err != nil {
		return Draft{}, err
	}
	draft.ID = "standalone:" + userID
	draft.ConversationID = ""
	draft.ThreadID = ""
	draft.Attachments = attachments
	draft.UpdatedAt = time.Now().UTC()
	s.mu.Lock()
	if current, ok := s.drafts[draft.ID]; ok && draft.Revision != "" && current.Revision != draft.Revision {
		s.mu.Unlock()
		return Draft{}, errConflict
	}
	draft.Revision = newID("draft")
	s.drafts[draft.ID] = draft
	s.publishLocked(userID, Event{Type: "draft.standalone_updated", ID: draft.ID})
	s.mu.Unlock()
	return draft, nil
}

func (s *MemoryStore) CreateOutgoing(_ context.Context, userID string, outgoing OutgoingMessage) (OutgoingResult, error) {
	outgoing.Subject = strings.TrimSpace(outgoing.Subject)
	outgoing.Body = strings.TrimSpace(outgoing.Body)
	outgoing.HTML = sanitizeEmailHTML(outgoing.HTML)
	if !validHeaderValue(outgoing.Subject) || len(outgoing.Subject) > 998 || outgoing.Body == "" || len(outgoing.Body) > 1_000_000 || len(outgoing.HTML) > 1_000_000 || !validEnvelope(outgoing.Recipients, outgoing.CC, outgoing.BCC) {
		return OutgoingResult{}, errInvalid
	}
	undoWindow, err := outgoingUndoWindow(outgoing.SendDelaySeconds)
	if err != nil {
		return OutgoingResult{}, err
	}
	if outgoing.SubmissionID == "" {
		outgoing.SubmissionID = newID("submission")
	}
	if !validSubmissionID(outgoing.SubmissionID) {
		return OutgoingResult{}, errInvalid
	}
	fingerprint, err := outgoingFingerprint(outgoing)
	if err != nil {
		return OutgoingResult{}, err
	}
	account, ok := s.account(outgoing.AccountID)
	if !ok {
		return OutgoingResult{}, errInvalid
	}
	draftBody, draftHTML := outgoing.Body, outgoing.HTML
	if err := appendAccountSignature(&outgoing, account.Signature, account.SignatureHTML); err != nil {
		return OutgoingResult{}, err
	}
	attachments, err := s.attachmentMetadata(userID, outgoing.AttachmentIDs)
	if err != nil {
		return OutgoingResult{}, err
	}
	now := time.Now().UTC()
	sendAt := now.Add(undoWindow)
	outboxID := newID("outbox")
	message := Message{
		ID: newID("message"), ThreadID: outgoing.ThreadID, Sender: "you", Author: "You",
		Address: account.Address, Recipients: recipientAddresses(outgoing.Recipients),
		CC: recipientAddresses(outgoing.CC), BCC: recipientAddresses(outgoing.BCC), Topic: outgoing.Subject, SentAt: now,
		Body: []string{outgoing.Body}, HTML: outgoing.HTML, Attachments: attachments, Delivery: "waiting",
	}
	if message.ThreadID == "" {
		message.ThreadID = newID("thread")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.outbox {
		if existing.UserID != userID || existing.SubmissionID != outgoing.SubmissionID {
			continue
		}
		if existing.Fingerprint != fingerprint || existing.Canceled {
			return OutgoingResult{}, errConflict
		}
		return existing.Result, nil
	}
	participants := append(append(append([]Recipient(nil), outgoing.Recipients...), outgoing.CC...), outgoing.BCC...)
	if outgoing.ConversationID == "" {
		participantKey := recipientKey(participants)
		for _, conversation := range s.conversations {
			if addressKey(conversation.Address) == participantKey {
				outgoing.ConversationID = conversation.ID
				break
			}
		}
	}
	if outgoing.ConversationID != "" {
		for i := range s.conversations {
			if s.conversations[i].ID != outgoing.ConversationID {
				continue
			}
			s.conversations[i].Messages = append(s.conversations[i].Messages, message)
			s.conversations[i].Preview = draftBody
			s.conversations[i].Updated = message.SentAt
			s.drafts[outgoing.ConversationID] = Draft{ConversationID: outgoing.ConversationID, AccountID: outgoing.AccountID,
				Recipients: append([]Recipient(nil), outgoing.Recipients...), CC: append([]Recipient(nil), outgoing.CC...),
				BCC: append([]Recipient(nil), outgoing.BCC...), Subject: outgoing.Subject, Body: draftBody, HTML: draftHTML,
				AttachmentIDs: append([]string(nil), outgoing.AttachmentIDs...), UpdatedAt: now}
			result := OutgoingResult{ConversationID: outgoing.ConversationID, OutboxID: outboxID, QueuedAt: now, SendAt: sendAt, Message: message}
			s.outbox[outboxID] = memoryOutbox{UserID: userID, ConversationID: outgoing.ConversationID, MessageID: message.ID, SendAt: sendAt,
				SubmissionID: outgoing.SubmissionID, Fingerprint: fingerprint, Result: result}
			s.publishLocked(userID, Event{Type: "outbox.created", ID: message.ID})
			return result, nil
		}
		return OutgoingResult{}, errNotFound
	}
	names := make([]string, 0, len(participants))
	addresses := make([]string, 0, len(participants))
	for _, participant := range participants {
		name := strings.TrimSpace(participant.Name)
		if name == "" {
			name = participant.Address
		}
		names = append(names, name)
		addresses = append(addresses, strings.ToLower(strings.TrimSpace(participant.Address)))
	}
	name := strings.Join(names, ", ")
	conversation := Conversation{
		ID: newID("conversation"), Name: name, Address: strings.Join(addresses, ", "), Initials: initials(name), Color: "#5f6f78",
		Preview: draftBody, Updated: message.SentAt, Account: outgoing.AccountID, Folders: []string{"people"}, Messages: []Message{message},
	}
	s.conversations = append(s.conversations, conversation)
	s.drafts[conversation.ID] = Draft{ConversationID: conversation.ID, AccountID: outgoing.AccountID,
		Recipients: append([]Recipient(nil), outgoing.Recipients...), CC: append([]Recipient(nil), outgoing.CC...),
		BCC: append([]Recipient(nil), outgoing.BCC...), Subject: outgoing.Subject, Body: draftBody, HTML: draftHTML,
		AttachmentIDs: append([]string(nil), outgoing.AttachmentIDs...), UpdatedAt: now}
	result := OutgoingResult{ConversationID: conversation.ID, OutboxID: outboxID, QueuedAt: now, SendAt: sendAt, Message: message}
	s.outbox[outboxID] = memoryOutbox{UserID: userID, ConversationID: conversation.ID, MessageID: message.ID, SendAt: sendAt, CreatedConversation: true,
		SubmissionID: outgoing.SubmissionID, Fingerprint: fingerprint, Result: result}
	s.publishLocked(userID, Event{Type: "outbox.created", ID: message.ID})
	return result, nil
}

func validSubmissionID(value string) bool {
	if len(value) < 16 || len(value) > 128 {
		return false
	}
	for _, character := range value {
		if character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' || character == '-' || character == '_' {
			continue
		}
		return false
	}
	return true
}

func outgoingFingerprint(outgoing OutgoingMessage) ([sha256.Size]byte, error) {
	outgoing.SubmissionID = ""
	outgoing.DraftRevision = ""
	encoded, err := json.Marshal(outgoing)
	if err != nil {
		return [sha256.Size]byte{}, fmt.Errorf("encode outgoing fingerprint: %w", err)
	}
	return sha256.Sum256(encoded), nil
}

func recipientKey(recipients []Recipient) string {
	addresses := recipientAddresses(recipients)
	sort.Strings(addresses)
	return strings.Join(addresses, "\x1f")
}

func addressKey(value string) string {
	addresses := strings.Split(value, ",")
	for index := range addresses {
		addresses[index] = strings.ToLower(strings.TrimSpace(addresses[index]))
	}
	sort.Strings(addresses)
	return strings.Join(addresses, "\x1f")
}

func (s *MemoryStore) CancelOutgoing(_ context.Context, userID, outboxID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	queued, ok := s.outbox[outboxID]
	if !ok || queued.UserID != userID {
		return errNotFound
	}
	if !time.Now().UTC().Before(queued.SendAt) {
		return errInvalid
	}
	movedStandaloneDraft := false
	for conversationIndex := range s.conversations {
		if s.conversations[conversationIndex].ID != queued.ConversationID {
			continue
		}
		messages := s.conversations[conversationIndex].Messages[:0]
		for _, message := range s.conversations[conversationIndex].Messages {
			if message.ID != queued.MessageID {
				messages = append(messages, message)
			}
		}
		if len(messages) == 0 && queued.CreatedConversation {
			if draft, hasDraft := s.drafts[queued.ConversationID]; hasDraft {
				draft.ID = "standalone:" + userID
				draft.ConversationID = ""
				draft.ThreadID = ""
				draft.UpdatedAt = time.Now().UTC()
				s.drafts[draft.ID] = draft
				delete(s.drafts, queued.ConversationID)
				movedStandaloneDraft = true
			}
			s.conversations = append(s.conversations[:conversationIndex], s.conversations[conversationIndex+1:]...)
		} else {
			s.conversations[conversationIndex].Messages = messages
			if len(messages) == 0 {
				draft := s.drafts[queued.ConversationID]
				s.conversations[conversationIndex].Preview = ""
				s.conversations[conversationIndex].Updated = draft.UpdatedAt
			} else {
				last := messages[len(messages)-1]
				s.conversations[conversationIndex].Preview = strings.Join(last.Body, " ")
				s.conversations[conversationIndex].Updated = last.SentAt
			}
		}
		break
	}
	queued.Canceled = true
	s.outbox[outboxID] = queued
	s.publishLocked(userID, Event{Type: "outbox.canceled", ID: queued.MessageID})
	if movedStandaloneDraft {
		s.publishLocked(userID, Event{Type: "draft.standalone_updated", ID: "standalone:" + userID})
	}
	return nil
}

func (s *MemoryStore) hasAccount(id string) bool {
	_, ok := s.account(id)
	return ok
}

func (s *MemoryStore) account(id string) (Account, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, account := range s.accounts {
		if account.ID == id {
			return account, true
		}
	}
	return Account{}, false
}

func validRecipients(recipients []Recipient) bool {
	if len(recipients) == 0 || len(recipients) > 50 {
		return false
	}
	seen := make(map[string]bool, len(recipients))
	for _, recipient := range recipients {
		address := strings.ToLower(strings.TrimSpace(recipient.Address))
		parsed, err := mail.ParseAddress(address)
		if err != nil || !strings.EqualFold(parsed.Address, address) || !validDisplayName(recipient.Name) || seen[address] {
			return false
		}
		seen[address] = true
	}
	return true
}

func validEnvelope(recipients, cc, bcc []Recipient) bool {
	if !validRecipients(recipients) || !validOptionalRecipients(cc) || !validOptionalRecipients(bcc) || len(recipients)+len(cc)+len(bcc) > 50 {
		return false
	}
	seen := make(map[string]bool, len(recipients)+len(cc)+len(bcc))
	for _, recipient := range append(append(append([]Recipient(nil), recipients...), cc...), bcc...) {
		address := strings.ToLower(strings.TrimSpace(recipient.Address))
		if seen[address] {
			return false
		}
		seen[address] = true
	}
	return true
}

func validDraftEnvelope(recipients, cc, bcc []Recipient) bool {
	if !validOptionalRecipients(recipients) || !validOptionalRecipients(cc) || !validOptionalRecipients(bcc) || len(recipients)+len(cc)+len(bcc) > 50 {
		return false
	}
	seen := make(map[string]bool, len(recipients)+len(cc)+len(bcc))
	for _, recipient := range append(append(append([]Recipient(nil), recipients...), cc...), bcc...) {
		address := strings.ToLower(strings.TrimSpace(recipient.Address))
		if seen[address] {
			return false
		}
		seen[address] = true
	}
	return true
}

func validAttachmentIDs(ids []string) bool {
	if len(ids) > maxOutgoingAttachments {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if strings.TrimSpace(id) == "" || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func validAttachmentUpload(name, contentType string, data []byte) bool {
	if name == "" || len(name) > 255 || len(contentType) > 255 || len(data) == 0 || len(data) > maxOutgoingAttachmentSize {
		return false
	}
	for _, character := range name {
		if character < 0x20 || character == 0x7f {
			return false
		}
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	return err == nil && mediaType != ""
}

func validOptionalRecipients(recipients []Recipient) bool {
	return len(recipients) == 0 || validRecipients(recipients)
}

func recipientAddresses(recipients []Recipient) []string {
	addresses := make([]string, 0, len(recipients))
	for _, recipient := range recipients {
		addresses = append(addresses, strings.ToLower(strings.TrimSpace(recipient.Address)))
	}
	return addresses
}

func validHeaderValue(value string) bool {
	value = strings.TrimSpace(value)
	return value != "" && !strings.ContainsAny(value, "\r\n")
}

func (s *MemoryStore) Subscribe(userID string) (<-chan Event, func()) {
	channel := make(chan Event, 16)
	s.mu.Lock()
	s.subscribers[channel] = userID
	s.mu.Unlock()
	return channel, func() {
		s.mu.Lock()
		delete(s.subscribers, channel)
		close(channel)
		s.mu.Unlock()
	}
}

func (s *MemoryStore) publishLocked(userID string, event Event) {
	for channel, subscriberUserID := range s.subscribers {
		if subscriberUserID != userID {
			continue
		}
		select {
		case channel <- event:
		default:
		}
	}
}

func newID(prefix string) string {
	bytes := make([]byte, 10)
	if _, err := rand.Read(bytes); err != nil {
		panic("secure random source is unavailable")
	}
	return prefix + "_" + hex.EncodeToString(bytes)
}

func initials(name string) string {
	fields := strings.Fields(name)
	if len(fields) == 0 {
		return "?"
	}
	result := []rune(strings.ToUpper(fields[0]))[:1]
	if len(fields) > 1 {
		result = append(result, []rune(strings.ToUpper(fields[len(fields)-1]))[0])
	}
	return string(result)
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func cloneConversation(source Conversation) Conversation {
	clone := source
	clone.Folders = append([]string(nil), source.Folders...)
	clone.PinnedFolders = append([]string(nil), source.PinnedFolders...)
	clone.Messages = append([]Message(nil), source.Messages...)
	for index := range clone.Messages {
		clone.Messages[index].Body = append([]string(nil), source.Messages[index].Body...)
		clone.Messages[index].Attachments = append([]Attachment(nil), source.Messages[index].Attachments...)
	}
	return clone
}
