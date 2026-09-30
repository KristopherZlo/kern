package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const microsoftInitialCursor = "microsoft:initial"

type MicrosoftProviderConfig struct {
	ClientID     string
	ClientSecret string
	BaseURL      string
	TokenURL     string
	HTTPClient   *http.Client
	RequireHTTPS bool
}

type MicrosoftProvider struct {
	pool           *pgxpool.Pool
	cipher         *CredentialCipher
	config         MicrosoftProviderConfig
	folderCache    sync.Map
	mailboxFolders sync.Map
}

type cachedMicrosoftFolders struct {
	IDs       []string
	ExpiresAt time.Time
}

type graphEmailAddress struct {
	Name    string `json:"name"`
	Address string `json:"address"`
}

type graphRecipient struct {
	EmailAddress graphEmailAddress `json:"emailAddress"`
}

type graphMessage struct {
	ID                     string            `json:"id"`
	ConversationID         string            `json:"conversationId"`
	InternetMessageID      string            `json:"internetMessageId"`
	Subject                string            `json:"subject"`
	Body                   graphItemBody     `json:"body"`
	BodyPreview            string            `json:"bodyPreview"`
	From                   graphRecipient    `json:"from"`
	ToRecipients           []graphRecipient  `json:"toRecipients"`
	CCRecipients           []graphRecipient  `json:"ccRecipients"`
	BCCRecipients          []graphRecipient  `json:"bccRecipients"`
	ReceivedDateTime       string            `json:"receivedDateTime"`
	SentDateTime           string            `json:"sentDateTime"`
	IsRead                 bool              `json:"isRead"`
	ParentFolderID         string            `json:"parentFolderId"`
	HasAttachments         bool              `json:"hasAttachments"`
	InternetMessageHeaders []ProviderHeader  `json:"internetMessageHeaders"`
	Attachments            []graphAttachment `json:"attachments"`
}

type graphAttachment struct {
	ODataType   string `json:"@odata.type"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	ContentType string `json:"contentType"`
	Size        int64  `json:"size"`
	IsInline    bool   `json:"isInline"`
	ContentID   string `json:"contentId"`
}

type graphItemBody struct {
	ContentType string `json:"contentType"`
	Content     string `json:"content"`
}

type graphDeltaValue struct {
	ID             string         `json:"id"`
	ConversationID string         `json:"conversationId"`
	Removed        map[string]any `json:"@removed"`
}

type graphDeltaResponse struct {
	Values    []graphDeltaValue `json:"value"`
	NextLink  string            `json:"@odata.nextLink"`
	DeltaLink string            `json:"@odata.deltaLink"`
}

type graphDeltaCursor struct {
	Links map[string]string `json:"links"`
}

type graphPageState struct {
	Folders []string          `json:"folders"`
	Index   int               `json:"index"`
	URL     string            `json:"url,omitempty"`
	Links   map[string]string `json:"links"`
}

func NewMicrosoftProvider(pool *pgxpool.Pool, cipher *CredentialCipher, config MicrosoftProviderConfig) (*MicrosoftProvider, error) {
	config.ClientID = strings.TrimSpace(config.ClientID)
	config.ClientSecret = strings.TrimSpace(config.ClientSecret)
	if pool == nil || cipher == nil || config.ClientID == "" || config.ClientSecret == "" {
		return nil, errors.New("Microsoft provider configuration is incomplete")
	}
	if config.BaseURL == "" {
		config.BaseURL = microsoftGraphEndpoint
	}
	if config.TokenURL == "" {
		config.TokenURL = microsoftTokenEndpoint
	}
	if config.HTTPClient == nil {
		config.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}
	for _, rawURL := range []string{config.BaseURL, config.TokenURL} {
		parsed, err := url.Parse(rawURL)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" || (config.RequireHTTPS && parsed.Scheme != "https") {
			return nil, errors.New("Microsoft provider contains an invalid URL")
		}
	}
	config.BaseURL = strings.TrimRight(config.BaseURL, "/")
	return &MicrosoftProvider{pool: pool, cipher: cipher, config: config}, nil
}

func (provider *MicrosoftProvider) Profile(ctx context.Context, accountID string) (ProviderProfile, error) {
	var profile microsoftIdentity
	if err := provider.doJSON(ctx, accountID, http.MethodGet, "/me?$select=mail,userPrincipalName", nil, &profile); err != nil {
		return ProviderProfile{}, err
	}
	address := strings.ToLower(strings.TrimSpace(profile.Mail))
	if address == "" {
		address = strings.ToLower(strings.TrimSpace(profile.UserPrincipalName))
	}
	if !validIdentityAddress(address) {
		return ProviderProfile{}, errors.New("Microsoft returned an invalid profile")
	}
	return ProviderProfile{Address: address, HistoryID: microsoftInitialCursor}, nil
}

func (provider *MicrosoftProvider) ListMessages(ctx context.Context, accountID, pageToken string, maxResults int) (ProviderMessagePage, error) {
	if maxResults < 1 || maxResults > 500 {
		return ProviderMessagePage{}, errInvalid
	}
	var state graphPageState
	var err error
	if pageToken == "" {
		state.Folders, err = provider.listFolderIDs(ctx, accountID)
		state.Links = make(map[string]string)
	} else {
		err = decodeGraphState(pageToken, &state)
	}
	if err != nil || len(state.Folders) == 0 || state.Index < 0 || state.Index > len(state.Folders) {
		return ProviderMessagePage{}, errProviderCursor
	}
	for state.Index < len(state.Folders) {
		folderID := state.Folders[state.Index]
		endpoint := state.URL
		if endpoint == "" {
			query := url.Values{"$select": {"id,conversationId"}, "$top": {strconv.Itoa(maxResults)}}
			endpoint = "/me/mailFolders/" + url.PathEscape(folderID) + "/messages/delta?" + query.Encode()
		}
		var response graphDeltaResponse
		if err := provider.doJSON(ctx, accountID, http.MethodGet, endpoint, nil, &response); errors.Is(err, errNotFound) {
			delete(state.Links, folderID)
			state.Index++
			state.URL = ""
			continue
		} else if err != nil {
			return ProviderMessagePage{}, err
		}
		messages := make([]ProviderMessageRef, 0, len(response.Values))
		for _, item := range response.Values {
			if item.ID != "" && item.Removed == nil {
				messages = append(messages, ProviderMessageRef{ID: item.ID, ThreadID: item.ConversationID})
			}
		}
		if response.NextLink != "" {
			state.URL = response.NextLink
			return ProviderMessagePage{Messages: messages, NextPageToken: encodeGraphState(state)}, nil
		}
		if response.DeltaLink == "" {
			return ProviderMessagePage{}, errors.New("Microsoft delta response did not contain a cursor")
		}
		state.Links[folderID] = response.DeltaLink
		state.Index++
		state.URL = ""
		if len(messages) > 0 && state.Index < len(state.Folders) {
			return ProviderMessagePage{Messages: messages, NextPageToken: encodeGraphState(state)}, nil
		}
		if state.Index == len(state.Folders) {
			return ProviderMessagePage{Messages: messages, SyncCursor: encodeGraphState(graphDeltaCursor{Links: state.Links})}, nil
		}
	}
	return ProviderMessagePage{}, errProviderCursor
}

func (provider *MicrosoftProvider) ListHistory(ctx context.Context, accountID, cursor, pageToken string) (ProviderHistoryPage, error) {
	if cursor == microsoftInitialCursor {
		return ProviderHistoryPage{HistoryID: cursor}, nil
	}
	var state graphPageState
	if pageToken != "" {
		if err := decodeGraphState(pageToken, &state); err != nil {
			return ProviderHistoryPage{}, errProviderCursor
		}
	} else {
		var stored graphDeltaCursor
		if err := decodeGraphState(cursor, &stored); err != nil || len(stored.Links) == 0 {
			return ProviderHistoryPage{}, errProviderCursor
		}
		folders, err := provider.listFolderIDs(ctx, accountID)
		if err != nil {
			return ProviderHistoryPage{}, err
		}
		state = graphPageState{Folders: folders, Links: make(map[string]string, len(folders))}
		for _, folderID := range folders {
			if link := stored.Links[folderID]; link != "" {
				state.Links[folderID] = link
			}
		}
	}
	if len(state.Folders) == 0 || state.Index < 0 || state.Index > len(state.Folders) {
		return ProviderHistoryPage{}, errProviderCursor
	}
	for state.Index < len(state.Folders) {
		folderID := state.Folders[state.Index]
		endpoint := state.URL
		if endpoint == "" {
			endpoint = state.Links[folderID]
			if endpoint == "" {
				query := url.Values{"$select": {"id,conversationId"}, "$top": {"100"}}
				endpoint = "/me/mailFolders/" + url.PathEscape(folderID) + "/messages/delta?" + query.Encode()
			}
		}
		var response graphDeltaResponse
		if err := provider.doJSON(ctx, accountID, http.MethodGet, endpoint, nil, &response); errors.Is(err, errNotFound) {
			delete(state.Links, folderID)
			state.Index++
			state.URL = ""
			continue
		} else if err != nil {
			return ProviderHistoryPage{}, err
		}
		changed := make([]string, 0, len(response.Values))
		for _, item := range response.Values {
			if item.ID == "" {
				continue
			}
			// A per-folder removal can be a move. Fetching the immutable ID distinguishes a move from a permanent deletion.
			changed = append(changed, item.ID)
		}
		if response.NextLink != "" {
			state.URL = response.NextLink
			return ProviderHistoryPage{ChangedIDs: changed, NextPageToken: encodeGraphState(state)}, nil
		}
		if response.DeltaLink == "" {
			return ProviderHistoryPage{}, errors.New("Microsoft delta response did not contain a cursor")
		}
		state.Links[folderID] = response.DeltaLink
		state.Index++
		state.URL = ""
		if len(changed) > 0 && state.Index < len(state.Folders) {
			return ProviderHistoryPage{ChangedIDs: changed, NextPageToken: encodeGraphState(state)}, nil
		}
		if state.Index == len(state.Folders) {
			return ProviderHistoryPage{ChangedIDs: changed,
				HistoryID: encodeGraphState(graphDeltaCursor{Links: state.Links})}, nil
		}
	}
	return ProviderHistoryPage{}, errProviderCursor
}

func encodeGraphState(value any) string {
	encoded, _ := json.Marshal(value)
	return base64.RawURLEncoding.EncodeToString(encoded)
}

func decodeGraphState(value string, target any) error {
	encoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(encoded) > 1<<20 {
		return errProviderCursor
	}
	if err := json.Unmarshal(encoded, target); err != nil {
		return errProviderCursor
	}
	return nil
}

func (provider *MicrosoftProvider) listFolderIDs(ctx context.Context, accountID string) ([]string, error) {
	if cached, ok := provider.mailboxFolders.Load(accountID); ok {
		folders := cached.(cachedMicrosoftFolders)
		if time.Now().Before(folders.ExpiresAt) {
			return append([]string(nil), folders.IDs...), nil
		}
	}
	queue := []string{"/me/mailFolders?$select=id,childFolderCount&$top=100"}
	result := make([]string, 0)
	seen := make(map[string]bool)
	for len(queue) > 0 {
		endpoint := queue[0]
		queue = queue[1:]
		for endpoint != "" {
			var response struct {
				Values []struct {
					ID               string `json:"id"`
					ChildFolderCount int    `json:"childFolderCount"`
				} `json:"value"`
				NextLink string `json:"@odata.nextLink"`
			}
			if err := provider.doJSON(ctx, accountID, http.MethodGet, endpoint, nil, &response); err != nil {
				return nil, err
			}
			for _, folder := range response.Values {
				if folder.ID == "" || seen[folder.ID] {
					continue
				}
				seen[folder.ID] = true
				result = append(result, folder.ID)
				if len(result) > 500 {
					return nil, errors.New("Microsoft mailbox contains too many folders")
				}
				if folder.ChildFolderCount > 0 {
					queue = append(queue, "/me/mailFolders/"+url.PathEscape(folder.ID)+"/childFolders?$select=id,childFolderCount&$top=100")
				}
			}
			endpoint = response.NextLink
		}
	}
	if len(result) == 0 {
		return nil, errors.New("Microsoft mailbox did not return any folders")
	}
	provider.mailboxFolders.Store(accountID, cachedMicrosoftFolders{IDs: append([]string(nil), result...), ExpiresAt: time.Now().Add(10 * time.Minute)})
	return result, nil
}

func (provider *MicrosoftProvider) GetMessage(ctx context.Context, accountID, messageID string) (ProviderMessage, error) {
	if strings.TrimSpace(messageID) == "" {
		return ProviderMessage{}, errInvalid
	}
	fields := "id,conversationId,internetMessageId,subject,body,bodyPreview,from,toRecipients,ccRecipients,bccRecipients,receivedDateTime,sentDateTime,isRead,parentFolderId,internetMessageHeaders"
	query := url.Values{"$select": {fields}, "$expand": {"attachments($select=id,name,contentType,size,isInline,contentId)"}}
	var source graphMessage
	if err := provider.doJSON(ctx, accountID, http.MethodGet,
		"/me/messages/"+url.PathEscape(messageID)+"?"+query.Encode(), nil, &source); err != nil {
		return ProviderMessage{}, err
	}
	if source.ID == "" || source.ConversationID == "" {
		return ProviderMessage{}, errors.New("Microsoft returned an invalid message")
	}
	received, err := time.Parse(time.RFC3339Nano, source.ReceivedDateTime)
	if err != nil {
		return ProviderMessage{}, errors.New("Microsoft returned an invalid message time")
	}
	headers := append([]ProviderHeader(nil), source.InternetMessageHeaders...)
	headers = ensureGraphHeader(headers, "Message-ID", source.InternetMessageID)
	headers = ensureGraphHeader(headers, "Subject", source.Subject)
	headers = ensureGraphHeader(headers, "From", formatGraphRecipient(source.From))
	headers = ensureGraphHeader(headers, "To", formatGraphRecipients(source.ToRecipients))
	headers = ensureGraphHeader(headers, "Cc", formatGraphRecipients(source.CCRecipients))
	headers = ensureGraphHeader(headers, "Bcc", formatGraphRecipients(source.BCCRecipients))
	date := source.SentDateTime
	if date == "" {
		date = source.ReceivedDateTime
	}
	if sent, parseErr := time.Parse(time.RFC3339Nano, date); parseErr == nil {
		headers = ensureGraphHeader(headers, "Date", sent.Format(time.RFC1123Z))
	}
	body := source.Body.Content
	mimeType := "text/html"
	if strings.EqualFold(source.Body.ContentType, "text") {
		mimeType = "text/plain"
	}
	if body == "" {
		body = source.BodyPreview
		mimeType = "text/plain"
	}
	parts := []ProviderPart{{PartID: "body", MimeType: mimeType,
		Body: ProviderPartBody{Size: int64(len([]byte(body))), Data: base64.RawURLEncoding.EncodeToString([]byte(body))}}}
	parts = append(parts, graphAttachmentParts(source.Attachments)...)
	labels := make([]string, 0, 2)
	if !source.IsRead {
		labels = append(labels, "UNREAD")
	}
	folderLabels, err := provider.folderLabels(ctx, accountID)
	if err != nil {
		return ProviderMessage{}, err
	}
	labels = append(labels, folderLabels[source.ParentFolderID]...)
	return ProviderMessage{ID: source.ID, ThreadID: source.ConversationID, LabelIDs: labels,
		InternalDate: strconv.FormatInt(received.UnixMilli(), 10), Payload: ProviderPart{MimeType: "multipart/mixed", Headers: headers, Parts: parts}}, nil
}

func ensureGraphHeader(headers []ProviderHeader, name, value string) []ProviderHeader {
	if value != "" && headerValue(headers, name) == "" {
		return append(headers, ProviderHeader{Name: name, Value: value})
	}
	return headers
}

func formatGraphRecipient(recipient graphRecipient) string {
	address := strings.TrimSpace(recipient.EmailAddress.Address)
	if address == "" {
		return ""
	}
	return (&mail.Address{Name: strings.TrimSpace(recipient.EmailAddress.Name), Address: address}).String()
}

func formatGraphRecipients(recipients []graphRecipient) string {
	values := make([]string, 0, len(recipients))
	for _, recipient := range recipients {
		if value := formatGraphRecipient(recipient); value != "" {
			values = append(values, value)
		}
	}
	return strings.Join(values, ", ")
}

func graphAttachmentParts(attachments []graphAttachment) []ProviderPart {
	parts := make([]ProviderPart, 0, len(attachments))
	for _, attachment := range attachments {
		if attachment.ODataType != "#microsoft.graph.fileAttachment" || attachment.ID == "" || attachment.Size < 0 || attachment.Size > 35<<20 {
			continue
		}
		disposition := "attachment"
		if attachment.IsInline || attachment.ContentID != "" {
			disposition = "inline"
		}
		headers := []ProviderHeader{{Name: "Content-Disposition", Value: disposition}}
		if attachment.ContentID != "" {
			headers = append(headers, ProviderHeader{Name: "Content-ID", Value: "<" + strings.Trim(attachment.ContentID, "<>") + ">"})
		}
		parts = append(parts, ProviderPart{PartID: attachment.ID, MimeType: attachment.ContentType, Filename: attachment.Name,
			Headers: headers, Body: ProviderPartBody{AttachmentID: attachment.ID, Size: attachment.Size}})
	}
	return parts
}

func (provider *MicrosoftProvider) folderLabels(ctx context.Context, accountID string) (map[string][]string, error) {
	if cached, ok := provider.folderCache.Load(accountID); ok {
		return cached.(map[string][]string), nil
	}
	result := make(map[string][]string)
	for folder, labels := range map[string][]string{"inbox": {"INBOX"}, "junkemail": {"SPAM"}, "deleteditems": {"TRASH"}, "sentitems": {"SENT"}} {
		var response struct {
			ID string `json:"id"`
		}
		if err := provider.doJSON(ctx, accountID, http.MethodGet, "/me/mailFolders/"+folder+"?$select=id", nil, &response); err != nil {
			return nil, err
		}
		if response.ID != "" {
			result[response.ID] = labels
		}
	}
	provider.folderCache.Store(accountID, result)
	return result, nil
}

func (provider *MicrosoftProvider) GetOriginal(ctx context.Context, accountID, messageID string) ([]byte, error) {
	if messageID == "" {
		return nil, errInvalid
	}
	return provider.doBytes(ctx, accountID, http.MethodGet, "/me/messages/"+url.PathEscape(messageID)+"/$value", "", nil, maxStoredBodyBytes)
}

func (provider *MicrosoftProvider) GetAttachment(ctx context.Context, accountID, messageID, attachmentID string) ([]byte, error) {
	if messageID == "" || attachmentID == "" {
		return nil, errInvalid
	}
	var response struct {
		ContentBytes string `json:"contentBytes"`
		Size         int64  `json:"size"`
	}
	path := "/me/messages/" + url.PathEscape(messageID) + "/attachments/" + url.PathEscape(attachmentID) + "?$select=contentBytes,size"
	if err := provider.doJSON(ctx, accountID, http.MethodGet, path, nil, &response); err != nil {
		return nil, err
	}
	if response.Size < 0 || response.Size > 35<<20 {
		return nil, errors.New("Microsoft attachment is too large")
	}
	data, err := base64.StdEncoding.DecodeString(response.ContentBytes)
	if err != nil || int64(len(data)) != response.Size {
		return nil, errors.New("Microsoft returned an invalid attachment")
	}
	return data, nil
}

func (provider *MicrosoftProvider) ModifyMessages(ctx context.Context, accountID string, messageIDs, addLabels, removeLabels []string) error {
	if len(messageIDs) == 0 || len(messageIDs) > 1000 || (len(addLabels) == 0 && len(removeLabels) == 0) {
		return errInvalid
	}
	if containsString(addLabels, "UNREAD") || containsString(removeLabels, "UNREAD") {
		isRead := containsString(removeLabels, "UNREAD")
		if err := provider.batchModify(ctx, accountID, messageIDs, http.MethodPatch, "", map[string]any{"isRead": isRead}); err != nil {
			return err
		}
	}
	destination := ""
	switch {
	case containsString(addLabels, "TRASH"):
		destination = "deleteditems"
	case containsString(addLabels, "SPAM"):
		destination = "junkemail"
	case containsString(addLabels, "INBOX") || containsString(removeLabels, "SPAM"):
		destination = "inbox"
	case containsString(removeLabels, "INBOX"):
		destination = "archive"
	}
	if destination == "" {
		return nil
	}
	var folder struct {
		ID string `json:"id"`
	}
	if err := provider.doJSON(ctx, accountID, http.MethodGet, "/me/mailFolders/"+destination+"?$select=id", nil, &folder); err != nil {
		return err
	}
	if folder.ID == "" {
		return errors.New("Microsoft destination folder is unavailable")
	}
	return provider.batchModify(ctx, accountID, messageIDs, http.MethodPost, "/move", map[string]any{"destinationId": folder.ID})
}

func (provider *MicrosoftProvider) batchModify(ctx context.Context, accountID string, messageIDs []string, method, suffix string, body map[string]any) error {
	for start := 0; start < len(messageIDs); start += 20 {
		end := min(start+20, len(messageIDs))
		requests := make([]map[string]any, 0, end-start)
		for index, messageID := range messageIDs[start:end] {
			requests = append(requests, map[string]any{"id": strconv.Itoa(index), "method": method,
				"url":     "/me/messages/" + url.PathEscape(messageID) + suffix,
				"headers": map[string]string{"Content-Type": "application/json"}, "body": body})
		}
		var response struct {
			Responses []struct {
				Status  int               `json:"status"`
				Headers map[string]string `json:"headers"`
			} `json:"responses"`
		}
		if err := provider.doJSON(ctx, accountID, http.MethodPost, "/$batch", map[string]any{"requests": requests}, &response); err != nil {
			return err
		}
		if len(response.Responses) != len(requests) {
			return errors.New("Microsoft returned an incomplete batch response")
		}
		for _, item := range response.Responses {
			if item.Status == http.StatusTooManyRequests {
				seconds, _ := strconv.Atoi(item.Headers["Retry-After"])
				return &providerRequestError{cause: errProviderRateLimit, retryAfter: time.Duration(seconds) * time.Second}
			}
			if item.Status < 200 || item.Status >= 300 {
				return fmt.Errorf("Microsoft batch item returned status %d", item.Status)
			}
		}
	}
	return nil
}

func (provider *MicrosoftProvider) SendMessage(ctx context.Context, accountID, _ string, raw []byte) (ProviderSentMessage, error) {
	if len(raw) == 0 || len(raw) > 35<<20 {
		return ProviderSentMessage{}, errInvalid
	}
	encoded := []byte(base64.StdEncoding.EncodeToString(raw))
	if _, err := provider.doBytes(ctx, accountID, http.MethodPost, "/me/sendMail", "text/plain", encoded, 1<<20); err != nil {
		if ambiguousProviderDelivery(err) {
			return ProviderSentMessage{}, errors.Join(errProviderDeliveryUnknown, err)
		}
		return ProviderSentMessage{}, err
	}
	return ProviderSentMessage{LabelIDs: []string{"SENT"}, DeferredIdentity: true}, nil
}

func (provider *MicrosoftProvider) doJSON(ctx context.Context, accountID, method, endpoint string, body, target any) error {
	var encoded []byte
	var err error
	if body != nil {
		encoded, err = json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode Microsoft request: %w", err)
		}
	}
	data, err := provider.doBytes(ctx, accountID, method, endpoint, "application/json", encoded, 50<<20)
	if err != nil || target == nil {
		return err
	}
	if err := json.Unmarshal(data, target); err != nil {
		return fmt.Errorf("decode Microsoft response: %w", err)
	}
	return nil
}

func (provider *MicrosoftProvider) doBytes(ctx context.Context, accountID, method, endpoint, contentType string, body []byte, limit int64) ([]byte, error) {
	resolved, err := provider.resolveEndpoint(endpoint)
	if err != nil {
		return nil, err
	}
	for attempt := 0; attempt < 2; attempt++ {
		token, err := provider.accessToken(ctx, accountID, attempt > 0)
		if err != nil {
			return nil, err
		}
		request, err := http.NewRequestWithContext(ctx, method, resolved, bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("create Microsoft request: %w", err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Accept", "application/json")
		request.Header.Set("Prefer", `IdType="ImmutableId", outlook.body-content-type="html"`)
		if len(body) > 0 {
			request.Header.Set("Content-Type", contentType)
		}
		response, err := provider.config.HTTPClient.Do(request)
		if err != nil {
			return nil, &providerRequestError{cause: fmt.Errorf("call Microsoft Graph: %w", err), ambiguous: method != http.MethodGet}
		}
		if response.StatusCode == http.StatusUnauthorized && attempt == 0 {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
			response.Body.Close()
			continue
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
			response.Body.Close()
			switch response.StatusCode {
			case http.StatusTooManyRequests:
				return nil, &providerRequestError{cause: errProviderRateLimit, retryAfter: responseRetryAfter(response)}
			case http.StatusGone:
				return nil, errProviderCursor
			case http.StatusNotFound:
				return nil, errNotFound
			case http.StatusUnauthorized, http.StatusForbidden:
				return nil, errProviderAuthorization
			}
			if response.StatusCode >= http.StatusInternalServerError {
				return nil, &providerRequestError{cause: fmt.Errorf("Microsoft Graph returned status %d", response.StatusCode),
					retryAfter: responseRetryAfter(response), ambiguous: method != http.MethodGet}
			}
			return nil, fmt.Errorf("Microsoft Graph returned status %d", response.StatusCode)
		}
		defer response.Body.Close()
		data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
		if err != nil {
			return nil, fmt.Errorf("read Microsoft response: %w", err)
		}
		if int64(len(data)) > limit {
			return nil, errors.New("Microsoft response is too large")
		}
		return data, nil
	}
	return nil, errProviderAuthorization
}

func (provider *MicrosoftProvider) resolveEndpoint(endpoint string) (string, error) {
	if strings.HasPrefix(endpoint, "/") {
		return provider.config.BaseURL + endpoint, nil
	}
	candidate, err := url.Parse(endpoint)
	base, baseErr := url.Parse(provider.config.BaseURL)
	if err != nil || baseErr != nil || candidate.Scheme != base.Scheme || !strings.EqualFold(candidate.Host, base.Host) {
		return "", errProviderCursor
	}
	return candidate.String(), nil
}

func (provider *MicrosoftProvider) accessToken(ctx context.Context, accountID string, forceRefresh bool) (string, error) {
	var encrypted []byte
	err := provider.pool.QueryRow(ctx, `SELECT encrypted_credentials FROM mail_accounts
		WHERE id::text = $1 AND provider = 'microsoft'`, accountID).Scan(&encrypted)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errProviderAuthorization
	}
	if err != nil {
		return "", fmt.Errorf("load Microsoft credentials: %w", err)
	}
	var credentials GoogleCredentials
	if err := provider.cipher.Decrypt(encrypted, &credentials); err != nil {
		return "", err
	}
	if !forceRefresh && credentials.AccessToken != "" && time.Until(credentials.ExpiresAt) > time.Minute {
		return credentials.AccessToken, nil
	}
	if credentials.RefreshToken == "" {
		return "", errProviderAuthorization
	}
	transaction, err := provider.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("start Microsoft token refresh: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	if _, err := transaction.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "microsoft-token:"+accountID); err != nil {
		return "", fmt.Errorf("lock Microsoft token refresh: %w", err)
	}
	var currentEncrypted []byte
	if err := transaction.QueryRow(ctx, `SELECT encrypted_credentials FROM mail_accounts
		WHERE id::text = $1 AND provider = 'microsoft'`, accountID).Scan(&currentEncrypted); errors.Is(err, pgx.ErrNoRows) {
		return "", errProviderAuthorization
	} else if err != nil {
		return "", fmt.Errorf("reload Microsoft credentials: %w", err)
	}
	var current GoogleCredentials
	if err := provider.cipher.Decrypt(currentEncrypted, &current); err != nil {
		return "", err
	}
	if current.AccessToken != "" && time.Until(current.ExpiresAt) > time.Minute && (!forceRefresh || !bytes.Equal(currentEncrypted, encrypted)) {
		if err := transaction.Commit(ctx); err != nil {
			return "", fmt.Errorf("finish Microsoft token refresh check: %w", err)
		}
		return current.AccessToken, nil
	}
	form := url.Values{"client_id": {provider.config.ClientID}, "client_secret": {provider.config.ClientSecret},
		"grant_type": {"refresh_token"}, "refresh_token": {current.RefreshToken}, "scope": {microsoftScopes}}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, provider.config.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("create Microsoft token refresh request: %w", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := provider.config.HTTPClient.Do(request)
	if err != nil {
		return "", fmt.Errorf("refresh Microsoft token: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
		return "", errProviderAuthorization
	}
	var refreshed struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		Scope        string `json:"scope"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&refreshed); err != nil || refreshed.AccessToken == "" ||
		refreshed.ExpiresIn <= 0 || !strings.EqualFold(refreshed.TokenType, "Bearer") {
		return "", errProviderAuthorization
	}
	current.AccessToken = refreshed.AccessToken
	current.TokenType = refreshed.TokenType
	current.ExpiresAt = time.Now().UTC().Add(time.Duration(refreshed.ExpiresIn) * time.Second)
	if refreshed.RefreshToken != "" {
		current.RefreshToken = refreshed.RefreshToken
	}
	if refreshed.Scope != "" {
		current.Scope = refreshed.Scope
	}
	nextEncrypted, err := provider.cipher.Encrypt(current)
	if err != nil {
		return "", err
	}
	command, err := transaction.Exec(ctx, `UPDATE mail_accounts SET encrypted_credentials = $2
		WHERE id::text = $1 AND provider = 'microsoft' AND encrypted_credentials = $3`, accountID, nextEncrypted, currentEncrypted)
	if err != nil {
		return "", fmt.Errorf("store refreshed Microsoft token: %w", err)
	}
	if command.RowsAffected() != 1 {
		return "", errProviderAuthorization
	}
	if err := transaction.Commit(ctx); err != nil {
		return "", fmt.Errorf("commit refreshed Microsoft token: %w", err)
	}
	return current.AccessToken, nil
}
