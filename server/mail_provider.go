package main

import (
	"context"
	"time"
)

type ProviderProfile struct {
	Address   string
	HistoryID string
}

type ProviderMessageRef struct {
	ID       string `json:"id"`
	ThreadID string `json:"threadId"`
}

type ProviderMessagePage struct {
	Messages      []ProviderMessageRef
	NextPageToken string
	SyncCursor    string
}

type ProviderHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type ProviderPartBody struct {
	AttachmentID string `json:"attachmentId"`
	Size         int64  `json:"size"`
	Data         string `json:"data"`
}

type ProviderPart struct {
	PartID   string           `json:"partId"`
	MimeType string           `json:"mimeType"`
	Filename string           `json:"filename"`
	Headers  []ProviderHeader `json:"headers"`
	Body     ProviderPartBody `json:"body"`
	Parts    []ProviderPart   `json:"parts"`
}

type ProviderMessage struct {
	ID           string       `json:"id"`
	ThreadID     string       `json:"threadId"`
	HistoryID    string       `json:"historyId"`
	LabelIDs     []string     `json:"labelIds"`
	InternalDate string       `json:"internalDate"`
	Payload      ProviderPart `json:"payload"`
}

func (message ProviderMessage) ReceivedAt() time.Time {
	milliseconds, err := time.ParseDuration(message.InternalDate + "ms")
	if err != nil {
		return time.Time{}
	}
	return time.Unix(0, 0).UTC().Add(milliseconds)
}

type ProviderHistoryPage struct {
	ChangedIDs    []string
	DeletedIDs    []string
	NextPageToken string
	HistoryID     string
}

type ProviderSentMessage struct {
	ID               string   `json:"id"`
	ThreadID         string   `json:"threadId"`
	LabelIDs         []string `json:"labelIds"`
	DeferredIdentity bool     `json:"-"`
}

type ContactAvatarProvider interface {
	ContactAvatars(context.Context, string) (map[string]string, error)
}

type MailProvider interface {
	Profile(context.Context, string) (ProviderProfile, error)
	ListMessages(context.Context, string, string, int) (ProviderMessagePage, error)
	GetMessage(context.Context, string, string) (ProviderMessage, error)
	GetOriginal(context.Context, string, string) ([]byte, error)
	ListHistory(context.Context, string, string, string) (ProviderHistoryPage, error)
	ModifyMessages(context.Context, string, []string, []string, []string) error
	SendMessage(context.Context, string, string, []byte) (ProviderSentMessage, error)
	GetAttachment(context.Context, string, string, string) ([]byte, error)
}
