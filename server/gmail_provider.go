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
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const googleGmailEndpoint = "https://gmail.googleapis.com/gmail/v1"
const googlePeopleEndpoint = "https://people.googleapis.com/v1"

var (
	errProviderAuthorization   = errors.New("provider authorization failed")
	errProviderCursor          = errors.New("provider cursor expired")
	errProviderRateLimit       = errors.New("provider rate limit exceeded")
	errProviderContacts        = errors.New("provider contacts unavailable")
	errProviderDeliveryUnknown = errors.New("provider delivery is unknown")
)

type providerRequestError struct {
	cause      error
	retryAfter time.Duration
	ambiguous  bool
}

func (failure *providerRequestError) Error() string { return failure.cause.Error() }
func (failure *providerRequestError) Unwrap() error { return failure.cause }

func responseRetryAfter(response *http.Response) time.Duration {
	value := strings.TrimSpace(response.Header.Get("Retry-After"))
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if deadline, err := http.ParseTime(value); err == nil && deadline.After(time.Now()) {
		return time.Until(deadline)
	}
	return 0
}

func providerRetryAfter(err error) time.Duration {
	var failure *providerRequestError
	if errors.As(err, &failure) {
		return failure.retryAfter
	}
	return 0
}

func ambiguousProviderDelivery(err error) bool {
	var failure *providerRequestError
	return errors.As(err, &failure) && failure.ambiguous
}

type GmailConfig struct {
	ClientID      string
	ClientSecret  string
	BaseURL       string
	PeopleBaseURL string
	TokenURL      string
	HTTPClient    *http.Client
	RequireHTTPS  bool
}

type GmailProvider struct {
	pool   *pgxpool.Pool
	cipher *CredentialCipher
	config GmailConfig
}

func NewGmailProvider(pool *pgxpool.Pool, cipher *CredentialCipher, config GmailConfig) (*GmailProvider, error) {
	config.ClientID = strings.TrimSpace(config.ClientID)
	config.ClientSecret = strings.TrimSpace(config.ClientSecret)
	if pool == nil || cipher == nil || config.ClientID == "" || config.ClientSecret == "" {
		return nil, errors.New("Gmail provider configuration is incomplete")
	}
	if config.BaseURL == "" {
		config.BaseURL = googleGmailEndpoint
	}
	if config.TokenURL == "" {
		config.TokenURL = googleTokenEndpoint
	}
	if config.PeopleBaseURL == "" {
		config.PeopleBaseURL = googlePeopleEndpoint
	}
	if config.HTTPClient == nil {
		config.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}
	for _, rawURL := range []string{config.BaseURL, config.PeopleBaseURL, config.TokenURL} {
		parsed, err := url.Parse(rawURL)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" || (config.RequireHTTPS && parsed.Scheme != "https") {
			return nil, errors.New("Gmail provider contains an invalid URL")
		}
	}
	config.BaseURL = strings.TrimRight(config.BaseURL, "/")
	config.PeopleBaseURL = strings.TrimRight(config.PeopleBaseURL, "/")
	return &GmailProvider{pool: pool, cipher: cipher, config: config}, nil
}

func (provider *GmailProvider) ContactAvatars(ctx context.Context, accountID string) (map[string]string, error) {
	var encrypted []byte
	if err := provider.pool.QueryRow(ctx, `SELECT encrypted_credentials FROM mail_accounts WHERE id::text = $1 AND provider = 'google'`, accountID).Scan(&encrypted); err != nil {
		return nil, errProviderContacts
	}
	var credentials GoogleCredentials
	if err := provider.cipher.Decrypt(encrypted, &credentials); err != nil || !containsString(strings.Fields(credentials.Scope), googleContactsScope) {
		return nil, errProviderContacts
	}
	avatars := make(map[string]string)
	pageToken := ""
	for page := 0; page < 10; page++ {
		query := url.Values{"personFields": {"emailAddresses,photos"}, "pageSize": {"1000"}}
		if pageToken != "" {
			query.Set("pageToken", pageToken)
		}
		var response struct {
			Connections []struct {
				EmailAddresses []struct {
					Value string `json:"value"`
				} `json:"emailAddresses"`
				Photos []struct {
					URL     string `json:"url"`
					Default bool   `json:"default"`
				} `json:"photos"`
			} `json:"connections"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := provider.doGoogleJSON(ctx, accountID, provider.config.PeopleBaseURL+"/people/me/connections?"+query.Encode(), &response); err != nil {
			return nil, err
		}
		for _, person := range response.Connections {
			photoURL := ""
			for _, photo := range person.Photos {
				if !photo.Default {
					photoURL = safeGoogleAvatarURL(photo.URL)
					if photoURL != "" {
						break
					}
				}
			}
			if photoURL == "" {
				continue
			}
			for _, email := range person.EmailAddresses {
				address := strings.ToLower(strings.TrimSpace(email.Value))
				if address != "" {
					avatars[address] = photoURL
				}
			}
		}
		pageToken = response.NextPageToken
		if pageToken == "" {
			break
		}
	}
	return avatars, nil
}

func (provider *GmailProvider) doGoogleJSON(ctx context.Context, accountID, endpoint string, target any) error {
	for attempt := 0; attempt < 2; attempt++ {
		token, err := provider.accessToken(ctx, accountID, attempt > 0)
		if err != nil {
			return err
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return fmt.Errorf("create Google request: %w", err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Accept", "application/json")
		response, err := provider.config.HTTPClient.Do(request)
		if err != nil {
			return fmt.Errorf("call Google: %w", err)
		}
		if response.StatusCode == http.StatusUnauthorized && attempt == 0 {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
			response.Body.Close()
			continue
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
			response.Body.Close()
			if response.StatusCode == http.StatusTooManyRequests {
				return errProviderRateLimit
			}
			return errProviderContacts
		}
		defer response.Body.Close()
		if err := json.NewDecoder(io.LimitReader(response.Body, 10<<20)).Decode(target); err != nil {
			return fmt.Errorf("decode Google response: %w", err)
		}
		return nil
	}
	return errProviderContacts
}

func (provider *GmailProvider) Profile(ctx context.Context, accountID string) (ProviderProfile, error) {
	var result struct {
		Address   string `json:"emailAddress"`
		HistoryID string `json:"historyId"`
	}
	if err := provider.doJSON(ctx, accountID, http.MethodGet, "/users/me/profile", nil, nil, &result); err != nil {
		return ProviderProfile{}, err
	}
	if result.Address == "" || result.HistoryID == "" {
		return ProviderProfile{}, errors.New("Gmail returned an invalid profile")
	}
	return ProviderProfile{Address: result.Address, HistoryID: result.HistoryID}, nil
}

func (provider *GmailProvider) ListMessages(ctx context.Context, accountID, pageToken string, maxResults int) (ProviderMessagePage, error) {
	if maxResults < 1 || maxResults > 500 {
		return ProviderMessagePage{}, errInvalid
	}
	query := url.Values{"maxResults": {strconv.Itoa(maxResults)}, "includeSpamTrash": {"true"}}
	if pageToken != "" {
		query.Set("pageToken", pageToken)
	}
	var result struct {
		Messages      []ProviderMessageRef `json:"messages"`
		NextPageToken string               `json:"nextPageToken"`
	}
	if err := provider.doJSON(ctx, accountID, http.MethodGet, "/users/me/messages", query, nil, &result); err != nil {
		return ProviderMessagePage{}, err
	}
	return ProviderMessagePage{Messages: result.Messages, NextPageToken: result.NextPageToken}, nil
}

func (provider *GmailProvider) GetMessage(ctx context.Context, accountID, messageID string) (ProviderMessage, error) {
	if strings.TrimSpace(messageID) == "" {
		return ProviderMessage{}, errInvalid
	}
	var message ProviderMessage
	path := "/users/me/messages/" + url.PathEscape(messageID)
	if err := provider.doJSON(ctx, accountID, http.MethodGet, path, url.Values{"format": {"FULL"}}, nil, &message); err != nil {
		return ProviderMessage{}, err
	}
	if message.ID == "" || message.ThreadID == "" {
		return ProviderMessage{}, errors.New("Gmail returned an invalid message")
	}
	return message, nil
}

func (provider *GmailProvider) GetOriginal(ctx context.Context, accountID, messageID string) ([]byte, error) {
	if strings.TrimSpace(messageID) == "" {
		return nil, errInvalid
	}
	var response struct {
		Raw string `json:"raw"`
	}
	path := "/users/me/messages/" + url.PathEscape(messageID)
	if err := provider.doJSON(ctx, accountID, http.MethodGet, path, url.Values{"format": {"RAW"}}, nil, &response); err != nil {
		return nil, err
	}
	if response.Raw == "" || len(response.Raw) > base64.RawURLEncoding.EncodedLen(maxStoredBodyBytes) {
		return nil, errors.New("Gmail original message is unavailable or too large")
	}
	raw, err := decodeBase64URL(response.Raw)
	if err != nil || len(raw) > maxStoredBodyBytes {
		return nil, errors.New("Gmail returned an invalid original message")
	}
	return raw, nil
}

func (provider *GmailProvider) ListHistory(ctx context.Context, accountID, cursor, pageToken string) (ProviderHistoryPage, error) {
	if strings.TrimSpace(cursor) == "" {
		return ProviderHistoryPage{}, errInvalid
	}
	query := url.Values{"startHistoryId": {cursor}, "maxResults": {"500"}}
	for _, historyType := range []string{"messageAdded", "messageDeleted", "labelAdded", "labelRemoved"} {
		query.Add("historyTypes", historyType)
	}
	if pageToken != "" {
		query.Set("pageToken", pageToken)
	}
	type historyMessage struct {
		Message ProviderMessageRef `json:"message"`
	}
	var response struct {
		History []struct {
			MessagesAdded   []historyMessage `json:"messagesAdded"`
			MessagesDeleted []historyMessage `json:"messagesDeleted"`
			LabelsAdded     []historyMessage `json:"labelsAdded"`
			LabelsRemoved   []historyMessage `json:"labelsRemoved"`
		} `json:"history"`
		NextPageToken string `json:"nextPageToken"`
		HistoryID     string `json:"historyId"`
	}
	err := provider.doJSON(ctx, accountID, http.MethodGet, "/users/me/history", query, nil, &response)
	if err != nil {
		return ProviderHistoryPage{}, err
	}
	changed := make(map[string]bool)
	deleted := make(map[string]bool)
	for _, item := range response.History {
		for _, message := range item.MessagesAdded {
			changed[message.Message.ID] = true
		}
		for _, message := range item.LabelsAdded {
			changed[message.Message.ID] = true
		}
		for _, message := range item.LabelsRemoved {
			changed[message.Message.ID] = true
		}
		for _, message := range item.MessagesDeleted {
			deleted[message.Message.ID] = true
			delete(changed, message.Message.ID)
		}
	}
	return ProviderHistoryPage{ChangedIDs: mapKeys(changed), DeletedIDs: mapKeys(deleted),
		NextPageToken: response.NextPageToken, HistoryID: response.HistoryID}, nil
}

func mapKeys(values map[string]bool) []string {
	result := make([]string, 0, len(values))
	for value := range values {
		if value != "" {
			result = append(result, value)
		}
	}
	return result
}

func (provider *GmailProvider) ModifyMessages(ctx context.Context, accountID string, messageIDs, addLabels, removeLabels []string) error {
	if len(messageIDs) == 0 || len(messageIDs) > 1000 || (len(addLabels) == 0 && len(removeLabels) == 0) {
		return errInvalid
	}
	if len(messageIDs) == 1 {
		body := map[string][]string{"addLabelIds": addLabels, "removeLabelIds": removeLabels}
		return provider.doJSON(ctx, accountID, http.MethodPost, "/users/me/messages/"+url.PathEscape(messageIDs[0])+"/modify", nil, body, nil)
	}
	body := map[string][]string{"ids": messageIDs, "addLabelIds": addLabels, "removeLabelIds": removeLabels}
	return provider.doJSON(ctx, accountID, http.MethodPost, "/users/me/messages/batchModify", nil, body, nil)
}

func (provider *GmailProvider) SendMessage(ctx context.Context, accountID, threadID string, raw []byte) (ProviderSentMessage, error) {
	if len(raw) == 0 || len(raw) > 35<<20 {
		return ProviderSentMessage{}, errInvalid
	}
	body := struct {
		Raw      string `json:"raw"`
		ThreadID string `json:"threadId,omitempty"`
	}{Raw: base64.RawURLEncoding.EncodeToString(raw), ThreadID: threadID}
	var result ProviderSentMessage
	if err := provider.doJSON(ctx, accountID, http.MethodPost, "/users/me/messages/send", nil, body, &result); err != nil {
		if ambiguousProviderDelivery(err) {
			return ProviderSentMessage{}, errors.Join(errProviderDeliveryUnknown, err)
		}
		return ProviderSentMessage{}, err
	}
	if result.ID == "" || result.ThreadID == "" {
		return ProviderSentMessage{}, errors.New("Gmail returned an invalid send result")
	}
	return result, nil
}

func (provider *GmailProvider) GetAttachment(ctx context.Context, accountID, messageID, attachmentID string) ([]byte, error) {
	if messageID == "" || attachmentID == "" {
		return nil, errInvalid
	}
	var response struct {
		Data string `json:"data"`
		Size int64  `json:"size"`
	}
	path := "/users/me/messages/" + url.PathEscape(messageID) + "/attachments/" + url.PathEscape(attachmentID)
	if err := provider.doJSON(ctx, accountID, http.MethodGet, path, nil, nil, &response); err != nil {
		return nil, err
	}
	if response.Size < 0 || response.Size > 35<<20 {
		return nil, errors.New("Gmail attachment is too large")
	}
	data, err := decodeBase64URL(response.Data)
	if err != nil || int64(len(data)) != response.Size {
		return nil, errors.New("Gmail returned an invalid attachment")
	}
	return data, nil
}

func (provider *GmailProvider) doJSON(ctx context.Context, accountID, method, path string, query url.Values, body, target any) error {
	for attempt := 0; attempt < 2; attempt++ {
		token, err := provider.accessToken(ctx, accountID, attempt > 0)
		if err != nil {
			return err
		}
		var reader io.Reader
		if body != nil {
			encoded, err := json.Marshal(body)
			if err != nil {
				return fmt.Errorf("encode Gmail request: %w", err)
			}
			reader = bytes.NewReader(encoded)
		}
		endpoint := provider.config.BaseURL + path
		if len(query) > 0 {
			endpoint += "?" + query.Encode()
		}
		request, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
		if err != nil {
			return fmt.Errorf("create Gmail request: %w", err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Accept", "application/json")
		if body != nil {
			request.Header.Set("Content-Type", "application/json")
		}
		response, err := provider.config.HTTPClient.Do(request)
		if err != nil {
			return &providerRequestError{cause: fmt.Errorf("call Gmail: %w", err), ambiguous: true}
		}
		if response.StatusCode == http.StatusUnauthorized && attempt == 0 {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
			response.Body.Close()
			continue
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			var failure struct {
				Error struct {
					Errors []struct {
						Reason string `json:"reason"`
					} `json:"errors"`
				} `json:"error"`
			}
			_ = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&failure)
			response.Body.Close()
			if response.StatusCode == http.StatusTooManyRequests {
				return &providerRequestError{cause: errProviderRateLimit, retryAfter: responseRetryAfter(response)}
			}
			for _, detail := range failure.Error.Errors {
				if detail.Reason == "rateLimitExceeded" || detail.Reason == "userRateLimitExceeded" || detail.Reason == "dailyLimitExceeded" {
					return &providerRequestError{cause: errProviderRateLimit, retryAfter: responseRetryAfter(response)}
				}
			}
			if response.StatusCode == http.StatusNotFound && strings.HasSuffix(path, "/history") {
				return errProviderCursor
			}
			if response.StatusCode == http.StatusNotFound {
				return errNotFound
			}
			if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
				return errProviderAuthorization
			}
			if response.StatusCode >= http.StatusInternalServerError {
				return &providerRequestError{cause: fmt.Errorf("Gmail returned status %d", response.StatusCode),
					retryAfter: responseRetryAfter(response), ambiguous: true}
			}
			return fmt.Errorf("Gmail returned status %d", response.StatusCode)
		}
		defer response.Body.Close()
		if target == nil {
			_, err = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
			return err
		}
		limit := int64(10 << 20)
		if strings.Contains(path, "/attachments/") {
			limit = 50 << 20 // A 35 MiB attachment grows when encoded as base64.
		}
		if err := json.NewDecoder(io.LimitReader(response.Body, limit)).Decode(target); err != nil {
			return fmt.Errorf("decode Gmail response: %w", err)
		}
		return nil
	}
	return errProviderAuthorization
}

func (provider *GmailProvider) accessToken(ctx context.Context, accountID string, forceRefresh bool) (string, error) {
	var encrypted []byte
	err := provider.pool.QueryRow(ctx, `SELECT encrypted_credentials FROM mail_accounts
		WHERE id::text = $1 AND provider = 'google'`, accountID).Scan(&encrypted)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errProviderAuthorization
	}
	if err != nil {
		return "", fmt.Errorf("load Gmail credentials: %w", err)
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
		return "", fmt.Errorf("start Google token refresh: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	if _, err := transaction.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "gmail-token:"+accountID); err != nil {
		return "", fmt.Errorf("lock Google token refresh: %w", err)
	}
	var currentEncrypted []byte
	if err := transaction.QueryRow(ctx, `SELECT encrypted_credentials FROM mail_accounts
		WHERE id::text = $1 AND provider = 'google'`, accountID).Scan(&currentEncrypted); errors.Is(err, pgx.ErrNoRows) {
		return "", errProviderAuthorization
	} else if err != nil {
		return "", fmt.Errorf("reload Gmail credentials: %w", err)
	}
	var current GoogleCredentials
	if err := provider.cipher.Decrypt(currentEncrypted, &current); err != nil {
		return "", err
	}
	if current.AccessToken != "" && time.Until(current.ExpiresAt) > time.Minute && (!forceRefresh || !bytes.Equal(currentEncrypted, encrypted)) {
		if err := transaction.Commit(ctx); err != nil {
			return "", fmt.Errorf("finish Google token refresh check: %w", err)
		}
		return current.AccessToken, nil
	}
	credentials = current
	if credentials.RefreshToken == "" {
		return "", errProviderAuthorization
	}
	form := url.Values{
		"client_id": {provider.config.ClientID}, "client_secret": {provider.config.ClientSecret},
		"grant_type": {"refresh_token"}, "refresh_token": {credentials.RefreshToken},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, provider.config.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("create token refresh request: %w", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := provider.config.HTTPClient.Do(request)
	if err != nil {
		return "", fmt.Errorf("refresh Google token: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
		return "", errProviderAuthorization
	}
	var refreshed struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		Scope       string `json:"scope"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&refreshed); err != nil || refreshed.AccessToken == "" ||
		refreshed.ExpiresIn <= 0 || !strings.EqualFold(refreshed.TokenType, "Bearer") {
		return "", errProviderAuthorization
	}
	credentials.AccessToken = refreshed.AccessToken
	credentials.TokenType = refreshed.TokenType
	credentials.ExpiresAt = time.Now().UTC().Add(time.Duration(refreshed.ExpiresIn) * time.Second)
	if refreshed.Scope != "" {
		credentials.Scope = refreshed.Scope
	}
	encrypted, err = provider.cipher.Encrypt(credentials)
	if err != nil {
		return "", err
	}
	command, err := transaction.Exec(ctx, `UPDATE mail_accounts SET encrypted_credentials = $2
		WHERE id::text = $1 AND provider = 'google' AND encrypted_credentials = $3`, accountID, encrypted, currentEncrypted)
	if err != nil {
		return "", fmt.Errorf("store refreshed Google token: %w", err)
	}
	if command.RowsAffected() != 1 {
		var latestEncrypted []byte
		if err := transaction.QueryRow(ctx, `SELECT encrypted_credentials FROM mail_accounts
			WHERE id::text = $1 AND provider = 'google'`, accountID).Scan(&latestEncrypted); err != nil {
			return "", errProviderAuthorization
		}
		var latest GoogleCredentials
		if err := provider.cipher.Decrypt(latestEncrypted, &latest); err != nil || latest.AccessToken == "" || time.Until(latest.ExpiresAt) <= time.Minute {
			return "", errProviderAuthorization
		}
		if err := transaction.Commit(ctx); err != nil {
			return "", fmt.Errorf("finish concurrent Google token refresh: %w", err)
		}
		return latest.AccessToken, nil
	}
	if err := transaction.Commit(ctx); err != nil {
		return "", fmt.Errorf("commit refreshed Google token: %w", err)
	}
	return credentials.AccessToken, nil
}
