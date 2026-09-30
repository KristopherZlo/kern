package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

type API struct {
	store     Store
	sessions  *SessionManager
	google    *GoogleOAuth
	microsoft *MicrosoftOAuth
	options   APIOptions
	logger    *slog.Logger
}

const developmentUserID = "00000000-0000-0000-0000-000000000001"

const (
	sessionCookieName      = "kern_session"
	csrfCookieName         = "kern_csrf"
	oauthBindingCookieName = "kern_oauth_binding"
)

type APIOptions struct {
	AllowDevelopmentAuth bool
	SecureCookies        bool
	TriggerAccountSync   func(string)
	TriggerOutbox        func()
	ProviderActions      *ProviderActions
	PushSubscriptions    PushSubscriptions
	Microsoft            *MicrosoftOAuth
	eventKeepAlive       time.Duration
}

type sessionContextKey struct{}

func NewAPI(store Store, sessions *SessionManager, google *GoogleOAuth, options APIOptions, logger *slog.Logger) http.Handler {
	if options.eventKeepAlive <= 0 {
		options.eventKeepAlive = 25 * time.Second
	}
	api := &API{store: store, sessions: sessions, google: google, microsoft: options.Microsoft, options: options, logger: logger}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", api.health)
	mux.HandleFunc("GET /api/v1/auth/providers", api.authProviders)
	mux.HandleFunc("POST /api/v1/auth/development", api.developmentLogin)
	mux.HandleFunc("GET /api/v1/auth/google/start", api.googleLoginStart)
	mux.HandleFunc("GET /api/v1/auth/google/callback", api.googleCallback)
	mux.HandleFunc("GET /api/v1/auth/microsoft/start", api.microsoftLoginStart)
	mux.HandleFunc("GET /api/v1/auth/microsoft/callback", api.microsoftCallback)
	protected := http.NewServeMux()
	protected.HandleFunc("GET /api/v1/auth/session", api.sessionInfo)
	protected.HandleFunc("POST /api/v1/auth/logout", api.logout)
	protected.HandleFunc("GET /api/v1/sessions", api.listSessions)
	protected.HandleFunc("DELETE /api/v1/sessions/{id}", api.revokeSession)
	protected.HandleFunc("GET /api/v1/settings/push", api.pushConfiguration)
	protected.HandleFunc("PUT /api/v1/settings/push-subscription", api.savePushSubscription)
	protected.HandleFunc("DELETE /api/v1/settings/push-subscription", api.deletePushSubscription)
	protected.HandleFunc("GET /api/v1/accounts", api.accounts)
	protected.HandleFunc("POST /api/v1/accounts/google/start", api.googleAccountStart)
	protected.HandleFunc("POST /api/v1/accounts/microsoft/start", api.microsoftAccountStart)
	protected.HandleFunc("PATCH /api/v1/accounts/{id}", api.patchAccount)
	protected.HandleFunc("DELETE /api/v1/accounts/{id}", api.deleteAccount)
	protected.HandleFunc("POST /api/v1/accounts/{id}/sync", api.syncAccount)
	protected.HandleFunc("GET /api/v1/folders", api.folders)
	protected.HandleFunc("POST /api/v1/folders", api.createFolder)
	protected.HandleFunc("PATCH /api/v1/folders/{id}", api.updateFolder)
	protected.HandleFunc("GET /api/v1/conversations", api.conversations)
	protected.HandleFunc("GET /api/v1/conversations/{id}", api.conversation)
	protected.HandleFunc("PATCH /api/v1/conversations/{id}", api.patchConversation)
	protected.HandleFunc("PATCH /api/v1/conversations/read-state", api.setConversationReadStates)
	protected.HandleFunc("DELETE /api/v1/conversations", api.trashConversations)
	protected.HandleFunc("PATCH /api/v1/folders/{id}/read-state", api.setFolderReadState)
	protected.HandleFunc("PATCH /api/v1/messages/read-state", api.setReadStates)
	protected.HandleFunc("PATCH /api/v1/messages/{id}/read-state", api.setReadState)
	protected.HandleFunc("GET /api/v1/messages/{id}/original", api.originalMessage)
	protected.HandleFunc("POST /api/v1/attachments", api.uploadAttachment)
	protected.HandleFunc("GET /api/v1/attachments/{id}", api.downloadAttachment)
	protected.HandleFunc("PUT /api/v1/drafts/{conversationID}", api.saveDraft)
	protected.HandleFunc("GET /api/v1/drafts/new", api.standaloneDraft)
	protected.HandleFunc("PUT /api/v1/drafts/new", api.saveStandaloneDraft)
	protected.HandleFunc("POST /api/v1/outbox", api.createOutgoing)
	protected.HandleFunc("DELETE /api/v1/outbox/{id}", api.cancelOutgoing)
	protected.HandleFunc("GET /api/v1/events", api.events)
	mux.Handle("/api/v1/", api.requireSession(protected))
	return api.securityHeaders(api.recoverPanics(mux))
}

func (api *API) googleLoginStart(writer http.ResponseWriter, request *http.Request) {
	if api.google == nil {
		writeError(writer, http.StatusServiceUnavailable, "provider_unavailable", "Google sign-in is not configured.")
		return
	}
	start, err := api.google.Start(request.Context(), "login", "")
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	api.setOAuthBindingCookie(writer, start.Binding)
	http.Redirect(writer, request, start.AuthorizationURL, http.StatusSeeOther)
}

func (api *API) googleAccountStart(writer http.ResponseWriter, request *http.Request) {
	if api.google == nil {
		writeError(writer, http.StatusServiceUnavailable, "provider_unavailable", "Google account connection is not configured.")
		return
	}
	start, err := api.google.Start(request.Context(), "add_account", requestSession(request).UserID)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	api.setOAuthBindingCookie(writer, start.Binding)
	writeData(writer, http.StatusOK, map[string]string{"authorizationUrl": start.AuthorizationURL})
}

func (api *API) googleCallback(writer http.ResponseWriter, request *http.Request) {
	if api.google == nil {
		writeError(writer, http.StatusServiceUnavailable, "provider_unavailable", "Google sign-in is not configured.")
		return
	}
	if request.URL.Query().Get("error") != "" {
		api.clearOAuthBindingCookie(writer)
		api.redirectOAuthResult(writer, request, api.google.config.AppURL, "denied")
		return
	}
	binding, err := request.Cookie(oauthBindingCookieName)
	if err != nil {
		api.redirectOAuthResult(writer, request, api.google.config.AppURL, "invalid_state")
		return
	}
	result, err := api.google.Complete(request.Context(), request.URL.Query().Get("state"), binding.Value, request.URL.Query().Get("code"))
	api.clearOAuthBindingCookie(writer)
	if err != nil {
		if !errors.Is(err, errOAuthInvalidState) && !errors.Is(err, errOAuthProvider) && !errors.Is(err, errOAuthIdentity) {
			api.logger.Error("Google OAuth callback failed", "error", err)
		}
		api.redirectOAuthResult(writer, request, api.google.config.AppURL, oauthErrorReason(err))
		return
	}
	if result.Intent == "login" {
		credentials, err := api.sessions.Create(request.Context(), result.UserID, "Web browser")
		if err != nil {
			api.logger.Error("Google session creation failed", "error", err)
			api.redirectOAuthResult(writer, request, api.google.config.AppURL, "session_failed")
			return
		}
		api.setSessionCookies(writer, credentials)
	}
	if api.options.TriggerAccountSync != nil {
		api.options.TriggerAccountSync(result.AccountID)
	}
	api.redirectOAuthResult(writer, request, api.google.config.AppURL, "connected")
}

func (api *API) microsoftAccountStart(writer http.ResponseWriter, request *http.Request) {
	if api.microsoft == nil {
		writeError(writer, http.StatusServiceUnavailable, "provider_unavailable", "Outlook account connection is not configured.")
		return
	}
	start, err := api.microsoft.Start(request.Context(), "add_account", requestSession(request).UserID)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	api.setOAuthBindingCookie(writer, start.Binding)
	writeData(writer, http.StatusOK, map[string]string{"authorizationUrl": start.AuthorizationURL})
}

func (api *API) microsoftLoginStart(writer http.ResponseWriter, request *http.Request) {
	if api.microsoft == nil {
		writeError(writer, http.StatusServiceUnavailable, "provider_unavailable", "Microsoft sign-in is not configured.")
		return
	}
	start, err := api.microsoft.Start(request.Context(), "login", "")
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	api.setOAuthBindingCookie(writer, start.Binding)
	http.Redirect(writer, request, start.AuthorizationURL, http.StatusSeeOther)
}

func (api *API) microsoftCallback(writer http.ResponseWriter, request *http.Request) {
	if api.microsoft == nil {
		writeError(writer, http.StatusServiceUnavailable, "provider_unavailable", "Outlook account connection is not configured.")
		return
	}
	appURL := api.microsoft.config.AppURL
	if request.URL.Query().Get("error") != "" {
		api.clearOAuthBindingCookie(writer)
		api.redirectOAuthResult(writer, request, appURL, "denied")
		return
	}
	binding, err := request.Cookie(oauthBindingCookieName)
	if err != nil {
		api.redirectOAuthResult(writer, request, appURL, "invalid_state")
		return
	}
	result, err := api.microsoft.Complete(request.Context(), request.URL.Query().Get("state"), binding.Value, request.URL.Query().Get("code"))
	api.clearOAuthBindingCookie(writer)
	if err != nil {
		if !errors.Is(err, errOAuthInvalidState) && !errors.Is(err, errOAuthProvider) && !errors.Is(err, errOAuthIdentity) {
			api.logger.Error("Microsoft OAuth callback failed", "error", err)
		}
		api.redirectOAuthResult(writer, request, appURL, oauthErrorReason(err))
		return
	}
	if result.Intent == "login" {
		credentials, err := api.sessions.Create(request.Context(), result.UserID, "Web browser")
		if err != nil {
			api.logger.Error("Microsoft session creation failed", "error", err)
			api.redirectOAuthResult(writer, request, appURL, "session_failed")
			return
		}
		api.setSessionCookies(writer, credentials)
	}
	if api.options.TriggerAccountSync != nil {
		api.options.TriggerAccountSync(result.AccountID)
	}
	api.redirectOAuthResult(writer, request, appURL, "connected")
}

func oauthErrorReason(err error) string {
	switch {
	case errors.Is(err, errOAuthInvalidState):
		return "invalid_state"
	case errors.Is(err, errOAuthIdentity):
		return "invalid_identity"
	default:
		return "provider_failed"
	}
}

func (api *API) redirectOAuthResult(writer http.ResponseWriter, request *http.Request, appURL, result string) {
	target, err := url.Parse(appURL)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "The sign-in result cannot be opened.")
		return
	}
	query := target.Query()
	query.Set("oauth", result)
	target.RawQuery = query.Encode()
	http.Redirect(writer, request, target.String(), http.StatusSeeOther)
}

func (api *API) health(writer http.ResponseWriter, _ *http.Request) {
	writeJSON(writer, http.StatusOK, map[string]string{"status": "ok"})
}

func (api *API) authProviders(writer http.ResponseWriter, _ *http.Request) {
	writeData(writer, http.StatusOK, map[string]bool{
		"google":    api.google != nil,
		"microsoft": api.microsoft != nil,
	})
}

func (api *API) developmentLogin(writer http.ResponseWriter, request *http.Request) {
	if !api.options.AllowDevelopmentAuth || api.google != nil || api.microsoft != nil {
		writeError(writer, http.StatusNotFound, "not_found", "The requested endpoint does not exist.")
		return
	}
	var input struct {
		DeviceName string `json:"deviceName"`
	}
	if err := decodeJSON(writer, request, &input); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	deviceName := strings.TrimSpace(input.DeviceName)
	if deviceName == "" {
		deviceName = "Development browser"
	}
	if len(deviceName) > 80 {
		writeError(writer, http.StatusBadRequest, "invalid_request", "The device name is too long.")
		return
	}
	credentials, err := api.sessions.Create(request.Context(), developmentUserID, deviceName)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	api.setSessionCookies(writer, credentials)
	writeData(writer, http.StatusCreated, map[string]any{"userId": developmentUserID, "session": credentials.Session})
}

func (api *API) sessionInfo(writer http.ResponseWriter, request *http.Request) {
	session := requestSession(request)
	session.Current = true
	writeData(writer, http.StatusOK, map[string]any{"userId": session.UserID, "session": session})
}

func (api *API) logout(writer http.ResponseWriter, request *http.Request) {
	session := requestSession(request)
	if err := api.sessions.Revoke(request.Context(), session.UserID, session.ID); err != nil && !errors.Is(err, errNotFound) {
		api.writeStoreError(writer, err)
		return
	}
	api.clearSessionCookies(writer)
	writer.WriteHeader(http.StatusNoContent)
}

func (api *API) listSessions(writer http.ResponseWriter, request *http.Request) {
	current := requestSession(request)
	sessions, err := api.sessions.List(request.Context(), current.UserID, current.ID)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writeData(writer, http.StatusOK, sessions)
}

func (api *API) revokeSession(writer http.ResponseWriter, request *http.Request) {
	current := requestSession(request)
	sessionID := request.PathValue("id")
	if err := api.sessions.Revoke(request.Context(), current.UserID, sessionID); err != nil {
		api.writeStoreError(writer, err)
		return
	}
	if sessionID == current.ID {
		api.clearSessionCookies(writer)
	}
	writer.WriteHeader(http.StatusNoContent)
}

func (api *API) pushConfiguration(writer http.ResponseWriter, _ *http.Request) {
	if api.options.PushSubscriptions == nil {
		writeData(writer, http.StatusOK, PushConfiguration{})
		return
	}
	writeData(writer, http.StatusOK, api.options.PushSubscriptions.Configuration())
}

func (api *API) savePushSubscription(writer http.ResponseWriter, request *http.Request) {
	if api.options.PushSubscriptions == nil || !api.options.PushSubscriptions.Configuration().Enabled {
		writeError(writer, http.StatusServiceUnavailable, "push_unavailable", "Push notifications are not configured.")
		return
	}
	var subscription PushSubscription
	if err := decodeJSON(writer, request, &subscription); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	session := requestSession(request)
	if err := api.options.PushSubscriptions.Save(request.Context(), session.UserID, session.ID, subscription); err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func (api *API) deletePushSubscription(writer http.ResponseWriter, request *http.Request) {
	if api.options.PushSubscriptions == nil || !api.options.PushSubscriptions.Configuration().Enabled {
		writeError(writer, http.StatusServiceUnavailable, "push_unavailable", "Push notifications are not configured.")
		return
	}
	var input struct {
		Endpoint string `json:"endpoint"`
	}
	if err := decodeJSON(writer, request, &input); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err := api.options.PushSubscriptions.Delete(request.Context(), requestSession(request).UserID, input.Endpoint); err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func (api *API) accounts(writer http.ResponseWriter, request *http.Request) {
	accounts, err := api.store.Accounts(request.Context(), requestSession(request).UserID)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writeData(writer, http.StatusOK, accounts)
}

func (api *API) patchAccount(writer http.ResponseWriter, request *http.Request) {
	var input struct {
		DefaultSender *bool   `json:"defaultSender"`
		Signature     *string `json:"signature"`
		SignatureHTML *string `json:"signatureHtml"`
	}
	if err := decodeJSON(writer, request, &input); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if input.DefaultSender == nil && input.Signature == nil && input.SignatureHTML == nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", "Set an account property.")
		return
	}
	var account Account
	var err error
	if input.DefaultSender != nil {
		if !*input.DefaultSender {
			writeError(writer, http.StatusBadRequest, "invalid_request", "Set defaultSender to true.")
			return
		}
		account, err = api.store.SetDefaultAccount(request.Context(), requestSession(request).UserID, request.PathValue("id"))
	}
	if err == nil && (input.Signature != nil || input.SignatureHTML != nil) {
		signature, signatureHTML := "", ""
		if input.Signature != nil {
			signature = *input.Signature
		}
		if input.SignatureHTML != nil {
			signatureHTML = *input.SignatureHTML
		}
		account, err = api.store.SetAccountSignature(request.Context(), requestSession(request).UserID, request.PathValue("id"), signature, signatureHTML)
	}
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writeData(writer, http.StatusOK, account)
}

func (api *API) deleteAccount(writer http.ResponseWriter, request *http.Request) {
	if err := api.store.DeleteAccount(request.Context(), requestSession(request).UserID, request.PathValue("id")); err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func (api *API) syncAccount(writer http.ResponseWriter, request *http.Request) {
	if api.options.TriggerAccountSync == nil {
		writeError(writer, http.StatusServiceUnavailable, "provider_unavailable", "Email synchronization is not configured.")
		return
	}
	accountID := request.PathValue("id")
	accounts, err := api.store.Accounts(request.Context(), requestSession(request).UserID)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	owned := false
	for _, account := range accounts {
		if account.ID == accountID && (account.Provider == "google" || account.Provider == "microsoft") {
			owned = true
			break
		}
	}
	if !owned {
		api.writeStoreError(writer, errNotFound)
		return
	}
	api.options.TriggerAccountSync(accountID)
	writeData(writer, http.StatusAccepted, map[string]string{"status": "queued"})
}

func (api *API) folders(writer http.ResponseWriter, request *http.Request) {
	folders, err := api.store.Folders(request.Context(), requestSession(request).UserID, request.URL.Query().Get("account"))
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writeData(writer, http.StatusOK, folders)
}

func (api *API) createFolder(writer http.ResponseWriter, request *http.Request) {
	var input struct {
		Name  string       `json:"name"`
		Icon  string       `json:"icon"`
		Rules []FolderRule `json:"rules"`
	}
	if err := decodeJSON(writer, request, &input); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	folder, err := api.store.CreateFolder(request.Context(), requestSession(request).UserID, input.Name, input.Icon, input.Rules)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writeData(writer, http.StatusCreated, folder)
}

func (api *API) updateFolder(writer http.ResponseWriter, request *http.Request) {
	var input struct {
		Name  string       `json:"name"`
		Icon  string       `json:"icon"`
		Rules []FolderRule `json:"rules"`
	}
	if err := decodeJSON(writer, request, &input); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	folder, err := api.store.UpdateFolder(request.Context(), requestSession(request).UserID, request.PathValue("id"), input.Name, input.Icon, input.Rules)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writeData(writer, http.StatusOK, folder)
}

func (api *API) conversations(writer http.ResponseWriter, request *http.Request) {
	query := request.URL.Query()
	page, err := parsePage(query)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	conversations, err := api.store.Conversations(request.Context(), requestSession(request).UserID, query.Get("folder"), query.Get("account"), query.Get("q"), page)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writeData(writer, http.StatusOK, conversationPage(conversations, page.Limit))
}

func (api *API) conversation(writer http.ResponseWriter, request *http.Request) {
	page, err := parsePage(request.URL.Query())
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	conversation, err := api.store.Conversation(request.Context(), requestSession(request).UserID, request.PathValue("id"), page)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writeData(writer, http.StatusOK, conversation)
}

func (api *API) patchConversation(writer http.ResponseWriter, request *http.Request) {
	var patch ConversationPatch
	if err := decodeJSON(writer, request, &patch); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if patch.Pinned == nil && patch.Muted == nil && patch.Archived == nil && patch.Spam == nil && patch.FolderIDs == nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", "Provide one conversation state.")
		return
	}
	if api.options.ProviderActions != nil {
		if err := api.options.ProviderActions.PatchConversation(request.Context(), requestSession(request).UserID, request.PathValue("id"), patch); err != nil {
			api.writeStoreError(writer, err)
			return
		}
	}
	conversation, err := api.store.PatchConversation(request.Context(), requestSession(request).UserID, request.PathValue("id"), patch)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writeData(writer, http.StatusOK, conversation)
}

func (api *API) setReadState(writer http.ResponseWriter, request *http.Request) {
	var input struct {
		State string `json:"state"`
	}
	if err := decodeJSON(writer, request, &input); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if api.options.ProviderActions != nil {
		message, err := api.options.ProviderActions.SetReadState(request.Context(), requestSession(request).UserID, request.PathValue("id"), input.State)
		if err != nil {
			api.writeStoreError(writer, err)
			return
		}
		writeData(writer, http.StatusOK, message)
		return
	}
	message, err := api.store.SetReadState(request.Context(), requestSession(request).UserID, request.PathValue("id"), input.State)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writeData(writer, http.StatusOK, message)
}

func (api *API) setReadStates(writer http.ResponseWriter, request *http.Request) {
	var input struct {
		IDs   []string `json:"ids"`
		State string   `json:"state"`
	}
	if err := decodeJSON(writer, request, &input); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	seen := make(map[string]bool, len(input.IDs))
	ids := make([]string, 0, len(input.IDs))
	for _, id := range input.IDs {
		if id == "" {
			writeError(writer, http.StatusBadRequest, "invalid_request", "Message identifiers cannot be empty.")
			return
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 || len(ids) > 1000 {
		writeError(writer, http.StatusBadRequest, "invalid_request", "Provide between 1 and 1000 message identifiers.")
		return
	}
	if err := api.applyReadStates(request.Context(), requestSession(request).UserID, ids, input.State); err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func (api *API) setConversationReadStates(writer http.ResponseWriter, request *http.Request) {
	var input struct {
		IDs   []string `json:"ids"`
		State string   `json:"state"`
	}
	if err := decodeJSON(writer, request, &input); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if len(input.IDs) == 0 || len(input.IDs) > 100 {
		writeError(writer, http.StatusBadRequest, "invalid_request", "Provide between 1 and 100 conversation identifiers.")
		return
	}
	ids, err := api.store.MessageIDs(request.Context(), requestSession(request).UserID, MessageSelection{ConversationIDs: input.IDs})
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	if err := api.applyReadStates(request.Context(), requestSession(request).UserID, ids, input.State); err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func (api *API) setFolderReadState(writer http.ResponseWriter, request *http.Request) {
	var input struct {
		AccountID string `json:"accountId"`
		State     string `json:"state"`
	}
	if err := decodeJSON(writer, request, &input); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if input.State != "read" {
		writeError(writer, http.StatusBadRequest, "invalid_request", "A whole folder can only be marked as read.")
		return
	}
	ids, err := api.store.MessageIDs(request.Context(), requestSession(request).UserID, MessageSelection{
		FolderID: request.PathValue("id"), AccountID: input.AccountID, UnreadOnly: true,
	})
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	if err := api.applyReadStates(request.Context(), requestSession(request).UserID, ids, input.State); err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func (api *API) trashConversations(writer http.ResponseWriter, request *http.Request) {
	var input struct {
		IDs []string `json:"ids"`
	}
	if err := decodeJSON(writer, request, &input); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	seen := make(map[string]bool, len(input.IDs))
	ids := make([]string, 0, len(input.IDs))
	for _, id := range input.IDs {
		if id == "" || seen[id] {
			writeError(writer, http.StatusBadRequest, "invalid_request", "Conversation identifiers must be unique and non-empty.")
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 || len(ids) > 100 {
		writeError(writer, http.StatusBadRequest, "invalid_request", "Provide between 1 and 100 conversation identifiers.")
		return
	}
	if api.options.ProviderActions != nil {
		if err := api.options.ProviderActions.TrashConversations(request.Context(), requestSession(request).UserID, ids); err != nil {
			api.writeStoreError(writer, err)
			return
		}
	}
	if err := api.store.TrashConversations(request.Context(), requestSession(request).UserID, ids); err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func (api *API) applyReadStates(ctx context.Context, userID string, ids []string, state string) error {
	if state != "read" && state != "unread" && state != "keep" {
		return errInvalid
	}
	for start := 0; start < len(ids); start += 1000 {
		end := min(start+1000, len(ids))
		if api.options.ProviderActions != nil {
			if err := api.options.ProviderActions.SetReadStates(ctx, userID, ids[start:end], state); err != nil {
				return err
			}
			continue
		}
		for _, id := range ids[start:end] {
			if _, err := api.store.SetReadState(ctx, userID, id, state); err != nil {
				return err
			}
		}
	}
	return nil
}

func (api *API) originalMessage(writer http.ResponseWriter, request *http.Request) {
	if api.options.ProviderActions == nil {
		writeError(writer, http.StatusServiceUnavailable, "provider_unavailable", "The original message is not available.")
		return
	}
	source, err := api.options.ProviderActions.GetOriginal(request.Context(), requestSession(request).UserID, request.PathValue("id"))
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writer.Header().Set("Cache-Control", "private, no-store")
	writeData(writer, http.StatusOK, map[string]string{"source": string(source)})
}

func (api *API) uploadAttachment(writer http.ResponseWriter, request *http.Request) {
	inlineValue := request.URL.Query().Get("inline")
	if inlineValue != "" && inlineValue != "true" {
		writeError(writer, http.StatusBadRequest, "invalid_request", "The inline value must be true when present.")
		return
	}
	inline := inlineValue == "true"
	request.Body = http.MaxBytesReader(writer, request.Body, maxOutgoingAttachmentSize+(64<<10))
	reader, err := request.MultipartReader()
	if err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", "Upload one file as multipart form data.")
		return
	}
	var name string
	var data []byte
	fileFound := false
	for {
		part, partErr := reader.NextPart()
		if errors.Is(partErr, io.EOF) {
			break
		}
		if partErr != nil {
			writeAttachmentReadError(writer, partErr)
			return
		}
		if part.FormName() != "file" || part.FileName() == "" || fileFound {
			_ = part.Close()
			writeError(writer, http.StatusBadRequest, "invalid_request", "Upload one file in the file field.")
			return
		}
		fileFound = true
		name = cleanAttachmentName(part.FileName())
		data, err = io.ReadAll(io.LimitReader(part, maxOutgoingAttachmentSize+1))
		_ = part.Close()
		if err != nil {
			writeAttachmentReadError(writer, err)
			return
		}
		if len(data) > maxOutgoingAttachmentSize {
			writeError(writer, http.StatusRequestEntityTooLarge, "attachment_too_large", "The attachment is too large.")
			return
		}
	}
	if !fileFound || name == "" || len(name) > 255 || len(data) == 0 {
		writeError(writer, http.StatusBadRequest, "invalid_request", "Select a non-empty file with a valid name.")
		return
	}
	attachment, err := api.store.CreateAttachmentUpload(request.Context(), requestSession(request).UserID,
		name, http.DetectContentType(data), data, inline)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writeData(writer, http.StatusCreated, attachment)
}

func cleanAttachmentName(name string) string {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.TrimSpace(strings.Map(func(character rune) rune {
		if character < 0x20 || character == 0x7f {
			return -1
		}
		return character
	}, name))
	if name == "." || name == "/" {
		return ""
	}
	return name
}

func writeAttachmentReadError(writer http.ResponseWriter, err error) {
	var maxBytesError *http.MaxBytesError
	if errors.As(err, &maxBytesError) {
		writeError(writer, http.StatusRequestEntityTooLarge, "attachment_too_large", "The attachment is too large.")
		return
	}
	writeError(writer, http.StatusBadRequest, "invalid_request", "The attachment could not be read.")
}

func (api *API) downloadAttachment(writer http.ResponseWriter, request *http.Request) {
	if api.options.ProviderActions == nil {
		writeError(writer, http.StatusServiceUnavailable, "provider_unavailable", "The attachment provider is unavailable.")
		return
	}
	attachment, err := api.options.ProviderActions.GetAttachment(request.Context(), requestSession(request).UserID, request.PathValue("id"))
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	contentType, _, err := mime.ParseMediaType(attachment.Type)
	if err != nil {
		contentType = "application/octet-stream"
	}
	dispositionType := "attachment"
	if request.URL.Query().Get("inline") == "true" && attachment.Inline {
		dispositionType = "inline"
	}
	disposition := mime.FormatMediaType(dispositionType, map[string]string{"filename": attachment.Name})
	writer.Header().Set("Content-Type", contentType)
	writer.Header().Set("Content-Disposition", disposition)
	writer.Header().Set("Cache-Control", "private, no-store")
	writer.Header().Set("Content-Length", fmt.Sprint(len(attachment.Data)))
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(attachment.Data)
}

func (api *API) saveDraft(writer http.ResponseWriter, request *http.Request) {
	var draft Draft
	if err := decodeJSON(writer, request, &draft); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	saved, err := api.store.SaveDraft(request.Context(), requestSession(request).UserID, request.PathValue("conversationID"), draft)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writeData(writer, http.StatusOK, saved)
}

func (api *API) standaloneDraft(writer http.ResponseWriter, request *http.Request) {
	draft, err := api.store.StandaloneDraft(request.Context(), requestSession(request).UserID)
	if errors.Is(err, errNotFound) {
		writeData(writer, http.StatusOK, nil)
		return
	}
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writeData(writer, http.StatusOK, draft)
}

func (api *API) saveStandaloneDraft(writer http.ResponseWriter, request *http.Request) {
	var draft Draft
	if err := decodeJSON(writer, request, &draft); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	saved, err := api.store.SaveStandaloneDraft(request.Context(), requestSession(request).UserID, draft)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writeData(writer, http.StatusOK, saved)
}

func (api *API) createOutgoing(writer http.ResponseWriter, request *http.Request) {
	var outgoing OutgoingMessage
	if err := decodeJSON(writer, request, &outgoing); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	result, err := api.store.CreateOutgoing(request.Context(), requestSession(request).UserID, outgoing)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	if api.options.TriggerOutbox != nil {
		api.options.TriggerOutbox()
	}
	writeData(writer, http.StatusAccepted, result)
}

func (api *API) cancelOutgoing(writer http.ResponseWriter, request *http.Request) {
	if err := api.store.CancelOutgoing(request.Context(), requestSession(request).UserID, request.PathValue("id")); err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func (api *API) events(writer http.ResponseWriter, request *http.Request) {
	flusher, ok := writer.(http.Flusher)
	if !ok {
		writeError(writer, http.StatusInternalServerError, "stream_unavailable", "Live updates are unavailable.")
		return
	}
	_ = http.NewResponseController(writer).SetWriteDeadline(time.Time{})
	writer.Header().Set("Content-Type", "text/event-stream")
	writer.Header().Set("Cache-Control", "no-cache")
	writer.Header().Set("Connection", "keep-alive")
	writer.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(writer, ": connected\n\n")
	flusher.Flush()
	session := requestSession(request)
	events, unsubscribe := api.store.Subscribe(session.UserID)
	defer unsubscribe()
	keepAlive := time.NewTicker(api.options.eventKeepAlive)
	defer keepAlive.Stop()
	sessionActive := func() bool {
		active, err := api.sessions.IsActive(request.Context(), session.UserID, session.ID)
		if err != nil {
			api.logger.Warn("live session check failed", "error", err)
			return false
		}
		return active
	}
	for {
		select {
		case <-request.Context().Done():
			return
		case event := <-events:
			if !sessionActive() {
				return
			}
			data, _ := json.Marshal(event)
			_, _ = fmt.Fprintf(writer, "event: change\ndata: %s\n\n", data)
			flusher.Flush()
		case <-keepAlive.C:
			if !sessionActive() {
				return
			}
			_, _ = fmt.Fprint(writer, ": keep-alive\n\n")
			flusher.Flush()
		}
	}
}

func (api *API) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		cookie, err := request.Cookie(sessionCookieName)
		if err != nil || cookie.Value == "" {
			writeError(writer, http.StatusUnauthorized, "authentication_required", "Sign in to continue.")
			return
		}
		session, err := api.sessions.Find(request.Context(), cookie.Value)
		if errors.Is(err, errNotFound) {
			api.clearSessionCookies(writer)
			writeError(writer, http.StatusUnauthorized, "authentication_required", "Sign in to continue.")
			return
		}
		if err != nil {
			api.logger.Error("session lookup failed", "error", err)
			writeError(writer, http.StatusInternalServerError, "internal_error", "The request failed.")
			return
		}
		if request.Method != http.MethodGet && request.Method != http.MethodHead && request.Method != http.MethodOptions && !validCSRF(request, session) {
			writeError(writer, http.StatusForbidden, "invalid_csrf", "Refresh the page and try again.")
			return
		}
		context := context.WithValue(request.Context(), sessionContextKey{}, session)
		next.ServeHTTP(writer, request.WithContext(context))
	})
}

func validCSRF(request *http.Request, session Session) bool {
	cookie, err := request.Cookie(csrfCookieName)
	if err != nil || cookie.Value == "" {
		return false
	}
	header := request.Header.Get("X-CSRF-Token")
	if len(header) != len(cookie.Value) || subtle.ConstantTimeCompare([]byte(header), []byte(cookie.Value)) != 1 {
		return false
	}
	hash := sha256.Sum256([]byte(header))
	return subtle.ConstantTimeCompare(hash[:], session.csrfHash[:]) == 1
}

func requestSession(request *http.Request) Session {
	session, _ := request.Context().Value(sessionContextKey{}).(Session)
	return session
}

func (api *API) setSessionCookies(writer http.ResponseWriter, credentials SessionCredentials) {
	maxAge := int(time.Until(credentials.Session.ExpiresAt).Seconds())
	http.SetCookie(writer, &http.Cookie{Name: sessionCookieName, Value: credentials.Token, Path: "/", Expires: credentials.Session.ExpiresAt,
		MaxAge: maxAge, HttpOnly: true, Secure: api.options.SecureCookies, SameSite: http.SameSiteLaxMode})
	http.SetCookie(writer, &http.Cookie{Name: csrfCookieName, Value: credentials.CSRFToken, Path: "/", Expires: credentials.Session.ExpiresAt,
		MaxAge: maxAge, HttpOnly: false, Secure: api.options.SecureCookies, SameSite: http.SameSiteLaxMode})
}

func (api *API) clearSessionCookies(writer http.ResponseWriter) {
	for _, name := range []string{sessionCookieName, csrfCookieName} {
		http.SetCookie(writer, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, HttpOnly: name == sessionCookieName,
			Secure: api.options.SecureCookies, SameSite: http.SameSiteLaxMode})
	}
}

func (api *API) setOAuthBindingCookie(writer http.ResponseWriter, binding string) {
	http.SetCookie(writer, &http.Cookie{Name: oauthBindingCookieName, Value: binding, Path: "/api/v1/auth/",
		MaxAge: int(oauthStateLifetime.Seconds()), HttpOnly: true, Secure: api.options.SecureCookies, SameSite: http.SameSiteLaxMode})
}

func (api *API) clearOAuthBindingCookie(writer http.ResponseWriter) {
	http.SetCookie(writer, &http.Cookie{Name: oauthBindingCookieName, Value: "", Path: "/api/v1/auth/",
		MaxAge: -1, HttpOnly: true, Secure: api.options.SecureCookies, SameSite: http.SameSiteLaxMode})
}

func (api *API) writeStoreError(writer http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNotFound):
		writeError(writer, http.StatusNotFound, "not_found", "The requested item does not exist.")
	case errors.Is(err, errInvalid):
		writeError(writer, http.StatusBadRequest, "invalid_request", "Check the submitted values.")
	case errors.Is(err, errLastAccount):
		writeError(writer, http.StatusConflict, "last_account", "Keep one email account connected so that you can sign in again.")
	case errors.Is(err, errConflict):
		writeError(writer, http.StatusConflict, "conflict", "A newer change already exists. Reload it and try again.")
	case errors.Is(err, errPendingDelivery):
		writeError(writer, http.StatusConflict, "pending_delivery", "Cancel the pending send or wait for delivery before moving this conversation to Trash.")
	case errors.Is(err, errNotConfigured):
		writeError(writer, http.StatusServiceUnavailable, "service_unavailable", "The service is not configured.")
	case errors.Is(err, errProviderAuthorization):
		writeError(writer, http.StatusConflict, "provider_authorization", "Reconnect the email account and try again.")
	case errors.Is(err, errProviderRateLimit):
		writer.Header().Set("Retry-After", "60")
		writeError(writer, http.StatusTooManyRequests, "provider_rate_limit", "The mail provider is busy. Wait a minute and try again.")
	default:
		api.logger.Error("request failed", "error", err)
		writeError(writer, http.StatusInternalServerError, "internal_error", "The request failed.")
	}
}

func (api *API) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		writer.Header().Set("Referrer-Policy", "no-referrer")
		writer.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(writer, request)
	})
}

func (api *API) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				api.logger.Error("request panic", "method", request.Method, "path", request.URL.Path)
				writeError(writer, http.StatusInternalServerError, "internal_error", "The request failed.")
			}
		}()
		next.ServeHTTP(writer, request)
	})
}

func decodeJSON(writer http.ResponseWriter, request *http.Request, target any) error {
	request.Body = http.MaxBytesReader(writer, request.Body, 1<<20)
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return errors.New("The request body must contain valid JSON.")
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("The request body must contain one JSON value.")
	}
	return nil
}

func writeData(writer http.ResponseWriter, status int, data any) {
	writeJSON(writer, status, map[string]any{"data": data})
}

func writeError(writer http.ResponseWriter, status int, code, message string) {
	writeJSON(writer, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}
