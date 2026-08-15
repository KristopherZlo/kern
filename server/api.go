package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"
)

type API struct {
	store  Store
	logger *slog.Logger
	userID string
}

const developmentUserID = "00000000-0000-0000-0000-000000000001"

func NewAPI(store Store, logger *slog.Logger) http.Handler {
	api := &API{store: store, logger: logger, userID: developmentUserID}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", api.health)
	mux.HandleFunc("GET /api/v1/accounts", api.accounts)
	mux.HandleFunc("GET /api/v1/folders", api.folders)
	mux.HandleFunc("POST /api/v1/folders", api.createFolder)
	mux.HandleFunc("GET /api/v1/conversations", api.conversations)
	mux.HandleFunc("GET /api/v1/conversations/{id}", api.conversation)
	mux.HandleFunc("PATCH /api/v1/conversations/{id}", api.patchConversation)
	mux.HandleFunc("PATCH /api/v1/messages/{id}/read-state", api.setReadState)
	mux.HandleFunc("PUT /api/v1/drafts/{conversationID}", api.saveDraft)
	mux.HandleFunc("POST /api/v1/outbox", api.createOutgoing)
	mux.HandleFunc("GET /api/v1/events", api.events)
	return api.securityHeaders(api.recoverPanics(mux))
}

func (api *API) health(writer http.ResponseWriter, _ *http.Request) {
	writeJSON(writer, http.StatusOK, map[string]string{"status": "ok"})
}

func (api *API) accounts(writer http.ResponseWriter, request *http.Request) {
	accounts, err := api.store.Accounts(request.Context(), api.userID)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writeData(writer, http.StatusOK, accounts)
}

func (api *API) folders(writer http.ResponseWriter, request *http.Request) {
	folders, err := api.store.Folders(request.Context(), api.userID)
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
	folder, err := api.store.CreateFolder(request.Context(), api.userID, input.Name, input.Icon, input.Rules)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writeData(writer, http.StatusCreated, folder)
}

func (api *API) conversations(writer http.ResponseWriter, request *http.Request) {
	query := request.URL.Query()
	conversations, err := api.store.Conversations(request.Context(), api.userID, query.Get("folder"), query.Get("account"), query.Get("q"))
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writeData(writer, http.StatusOK, conversations)
}

func (api *API) conversation(writer http.ResponseWriter, request *http.Request) {
	conversation, err := api.store.Conversation(request.Context(), api.userID, request.PathValue("id"))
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
	conversation, err := api.store.PatchConversation(request.Context(), api.userID, request.PathValue("id"), patch)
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
	message, err := api.store.SetReadState(request.Context(), api.userID, request.PathValue("id"), input.State)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writeData(writer, http.StatusOK, message)
}

func (api *API) saveDraft(writer http.ResponseWriter, request *http.Request) {
	var draft Draft
	if err := decodeJSON(writer, request, &draft); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	saved, err := api.store.SaveDraft(request.Context(), api.userID, request.PathValue("conversationID"), draft)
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
	result, err := api.store.CreateOutgoing(request.Context(), api.userID, outgoing)
	if err != nil {
		api.writeStoreError(writer, err)
		return
	}
	writeData(writer, http.StatusAccepted, result)
}

func (api *API) events(writer http.ResponseWriter, request *http.Request) {
	flusher, ok := writer.(http.Flusher)
	if !ok {
		writeError(writer, http.StatusInternalServerError, "stream_unavailable", "Live updates are unavailable.")
		return
	}
	writer.Header().Set("Content-Type", "text/event-stream")
	writer.Header().Set("Cache-Control", "no-cache")
	writer.Header().Set("Connection", "keep-alive")
	writer.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(writer, ": connected\n\n")
	flusher.Flush()
	events, unsubscribe := api.store.Subscribe(api.userID)
	defer unsubscribe()
	keepAlive := time.NewTicker(25 * time.Second)
	defer keepAlive.Stop()
	for {
		select {
		case <-request.Context().Done():
			return
		case event := <-events:
			data, _ := json.Marshal(event)
			_, _ = fmt.Fprintf(writer, "event: change\ndata: %s\n\n", data)
			flusher.Flush()
		case <-keepAlive.C:
			_, _ = fmt.Fprint(writer, ": keep-alive\n\n")
			flusher.Flush()
		}
	}
}

func (api *API) writeStoreError(writer http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNotFound):
		writeError(writer, http.StatusNotFound, "not_found", "The requested item does not exist.")
	case errors.Is(err, errInvalid):
		writeError(writer, http.StatusBadRequest, "invalid_request", "Check the submitted values.")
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
