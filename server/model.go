package main

import "time"

type Account struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Address         string     `json:"address"`
	Provider        string     `json:"provider"`
	DefaultSender   bool       `json:"defaultSender"`
	Signature       string     `json:"signature,omitempty"`
	SignatureHTML   string     `json:"signatureHtml,omitempty"`
	LastSyncAt      *time.Time `json:"lastSyncAt,omitempty"`
	SyncError       string     `json:"syncError,omitempty"`
	HistoryComplete bool       `json:"historyComplete"`
	AvatarURL       string     `json:"avatarUrl,omitempty"`
}

type Attachment struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Type      string `json:"type"`
	Inline    bool   `json:"inline,omitempty"`
	ContentID string `json:"contentId,omitempty"`
}

type AttachmentDownload struct {
	Name   string
	Type   string
	Data   []byte
	Inline bool
}

type Message struct {
	ID               string       `json:"id"`
	ProviderID       string       `json:"providerId,omitempty"`
	ProviderThreadID string       `json:"providerThreadId,omitempty"`
	ThreadID         string       `json:"threadId"`
	Sender           string       `json:"sender"`
	Author           string       `json:"author"`
	Address          string       `json:"address"`
	Recipients       []string     `json:"recipients,omitempty"`
	CC               []string     `json:"cc,omitempty"`
	BCC              []string     `json:"bcc,omitempty"`
	Topic            string       `json:"topic"`
	SentAt           time.Time    `json:"sentAt"`
	Body             []string     `json:"body"`
	HTML             string       `json:"html,omitempty"`
	Attachments      []Attachment `json:"attachments,omitempty"`
	ReadState        string       `json:"readState,omitempty"`
	Delivery         string       `json:"delivery,omitempty"`
	UnsubscribeURL   string       `json:"unsubscribeUrl,omitempty"`
	OneClick         bool         `json:"oneClickUnsubscribe,omitempty"`
	AvatarURL        string       `json:"avatarUrl,omitempty"`
}

type Conversation struct {
	ID               string       `json:"id"`
	Name             string       `json:"name"`
	Address          string       `json:"address"`
	Initials         string       `json:"initials"`
	Color            string       `json:"color"`
	Preview          string       `json:"preview"`
	Updated          time.Time    `json:"updatedAt"`
	Unread           int          `json:"unreadCount"`
	Pinned           bool         `json:"pinned,omitempty"`
	PinnedFolders    []string     `json:"pinnedFolderIds,omitempty"`
	Muted            bool         `json:"muted,omitempty"`
	Draft            string       `json:"draft,omitempty"`
	DraftHTML        string       `json:"draftHtml,omitempty"`
	DraftAttachments []Attachment `json:"draftAttachments,omitempty"`
	DraftAccount     string       `json:"draftAccountId,omitempty"`
	DraftRecipients  []string     `json:"draftRecipients,omitempty"`
	DraftCC          []string     `json:"draftCc,omitempty"`
	DraftBCC         []string     `json:"draftBcc,omitempty"`
	DraftSubject     string       `json:"draftSubject,omitempty"`
	DraftThread      string       `json:"draftThreadId,omitempty"`
	DraftRevision    string       `json:"draftRevision,omitempty"`
	Account          string       `json:"accountId"`
	Folders          []string     `json:"folderIds"`
	Archived         bool         `json:"archived,omitempty"`
	Spam             bool         `json:"spam,omitempty"`
	Messages         []Message    `json:"messages"`
	NextCursor       string       `json:"nextCursor,omitempty"`
	AvatarURL        string       `json:"avatarUrl,omitempty"`
}

type Folder struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Icon        string       `json:"icon"`
	Order       int          `json:"order"`
	System      bool         `json:"system"`
	UnreadCount int          `json:"unreadCount"`
	Rules       []FolderRule `json:"rules,omitempty"`
}

type FolderRule struct {
	Field   string `json:"field"`
	Value   string `json:"value"`
	Exclude bool   `json:"exclude,omitempty"`
}

type Recipient struct {
	Name    string `json:"name,omitempty"`
	Address string `json:"address"`
}

type Draft struct {
	ID             string       `json:"id,omitempty"`
	ConversationID string       `json:"conversationId"`
	ThreadID       string       `json:"threadId,omitempty"`
	AccountID      string       `json:"accountId"`
	Recipients     []Recipient  `json:"recipients"`
	CC             []Recipient  `json:"cc,omitempty"`
	BCC            []Recipient  `json:"bcc,omitempty"`
	Subject        string       `json:"subject"`
	Body           string       `json:"body"`
	HTML           string       `json:"html,omitempty"`
	AttachmentIDs  []string     `json:"attachmentIds,omitempty"`
	Attachments    []Attachment `json:"attachments,omitempty"`
	UpdatedAt      time.Time    `json:"updatedAt"`
	Revision       string       `json:"revision,omitempty"`
}

type OutgoingMessage struct {
	SubmissionID     string      `json:"submissionId,omitempty"`
	DraftRevision    string      `json:"draftRevision,omitempty"`
	StandaloneDraft  bool        `json:"standaloneDraft,omitempty"`
	ConversationID   string      `json:"conversationId,omitempty"`
	ThreadID         string      `json:"threadId,omitempty"`
	ReplyToID        string      `json:"replyToMessageId,omitempty"`
	AccountID        string      `json:"accountId"`
	Recipients       []Recipient `json:"recipients"`
	CC               []Recipient `json:"cc,omitempty"`
	BCC              []Recipient `json:"bcc,omitempty"`
	Subject          string      `json:"subject"`
	Body             string      `json:"body"`
	HTML             string      `json:"html,omitempty"`
	AttachmentIDs    []string    `json:"attachmentIds,omitempty"`
	SendDelaySeconds int         `json:"sendDelaySeconds,omitempty"`
}

type OutgoingResult struct {
	ConversationID string    `json:"conversationId"`
	OutboxID       string    `json:"outboxId"`
	QueuedAt       time.Time `json:"queuedAt"`
	SendAt         time.Time `json:"sendAt"`
	Message        Message   `json:"message"`
}

type Event struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}
