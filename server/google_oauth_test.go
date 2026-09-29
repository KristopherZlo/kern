package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestGoogleOAuthConnectsAndReusesAccount(t *testing.T) {
	fixture := newPostgresFixture(t)
	var expectedChallenge string
	provider := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/token":
			if err := request.ParseForm(); err != nil {
				t.Error(err)
				writer.WriteHeader(http.StatusBadRequest)
				return
			}
			challenge := sha256.Sum256([]byte(request.Form.Get("code_verifier")))
			if base64.RawURLEncoding.EncodeToString(challenge[:]) != expectedChallenge || request.Form.Get("client_secret") != "client-secret" {
				t.Error("token request did not contain valid PKCE or client credentials")
				writer.WriteHeader(http.StatusBadRequest)
				return
			}
			writer.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"access_token": "access-secret", "refresh_token": "refresh-secret", "token_type": "Bearer",
				"scope": googleMailScope + " openid email profile", "expires_in": 3600,
			})
		case "/userinfo":
			if request.Header.Get("Authorization") != "Bearer access-secret" {
				t.Error("identity request did not contain the access token")
				writer.WriteHeader(http.StatusUnauthorized)
				return
			}
			writer.Header().Set("Content-Type", "application/json")
			_, _ = writer.Write([]byte(`{"sub":"google-subject-1","email":"owner@example.com","email_verified":true,"name":"Owner Example","picture":"https://lh3.googleusercontent.com/owner"}`))
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer provider.Close()
	cipher, err := NewCredentialCipher(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewGoogleOAuth(fixture.store.pool, cipher, GoogleOAuthConfig{
		ClientID: "client-id", ClientSecret: "client-secret", RedirectURL: provider.URL + "/callback", AppURL: provider.URL,
		AuthURL: provider.URL + "/authorize", TokenURL: provider.URL + "/token", UserInfoURL: provider.URL + "/userinfo",
		RequireHTTPS: true,
	}); err == nil {
		t.Fatal("production OAuth accepted an HTTP URL")
	}
	oauth, err := NewGoogleOAuth(fixture.store.pool, cipher, GoogleOAuthConfig{
		ClientID: "client-id", ClientSecret: "client-secret", RedirectURL: provider.URL + "/callback", AppURL: provider.URL,
		AuthURL: provider.URL + "/authorize", TokenURL: provider.URL + "/token", UserInfoURL: provider.URL + "/userinfo",
	})
	if err != nil {
		t.Fatal(err)
	}
	sessionManager := NewPostgresSessionManager(fixture.store.pool)
	sessionCredentials, err := sessionManager.Create(t.Context(), fixture.userID, "OAuth browser")
	if err != nil {
		t.Fatal(err)
	}
	var triggeredAccount string
	api := NewAPI(fixture.store, sessionManager, oauth, APIOptions{TriggerAccountSync: func(accountID string) {
		triggeredAccount = accountID
	}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	addRequest := httptest.NewRequest(http.MethodPost, "/api/v1/accounts/google/start", nil)
	authenticateTestRequest(addRequest, sessionCredentials, true)
	addResponse := httptest.NewRecorder()
	api.ServeHTTP(addResponse, addRequest)
	if addResponse.Code != http.StatusOK || len(addResponse.Result().Cookies()) != 1 {
		t.Fatalf("account start status is %d", addResponse.Code)
	}
	var addStart struct {
		Data struct {
			AuthorizationURL string `json:"authorizationUrl"`
		} `json:"data"`
	}
	if err := json.NewDecoder(addResponse.Body).Decode(&addStart); err != nil {
		t.Fatal(err)
	}
	addURL, err := url.Parse(addStart.Data.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	expectedChallenge = addURL.Query().Get("code_challenge")
	callbackRequest := httptest.NewRequest(http.MethodGet, "/api/v1/auth/google/callback?state="+
		url.QueryEscape(addURL.Query().Get("state"))+"&code=route-code", nil)
	callbackRequest.AddCookie(addResponse.Result().Cookies()[0])
	callbackResponse := httptest.NewRecorder()
	api.ServeHTTP(callbackResponse, callbackRequest)
	if callbackResponse.Code != http.StatusSeeOther || triggeredAccount != fixture.accountID {
		t.Fatalf("callback status is %d and triggered account is %q", callbackResponse.Code, triggeredAccount)
	}
	loginRequest := httptest.NewRequest(http.MethodGet, "/api/v1/auth/google/start", nil)
	loginResponse := httptest.NewRecorder()
	api.ServeHTTP(loginResponse, loginRequest)
	if loginResponse.Code != http.StatusSeeOther || !strings.HasPrefix(loginResponse.Header().Get("Location"), provider.URL+"/authorize?") {
		t.Fatalf("login start status is %d", loginResponse.Code)
	}
	start, err := oauth.Start(t.Context(), "add_account", fixture.userID)
	if err != nil {
		t.Fatal(err)
	}
	authorizationURL, err := url.Parse(start.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	expectedChallenge = authorizationURL.Query().Get("code_challenge")
	if authorizationURL.Query().Get("access_type") != "offline" || authorizationURL.Query().Get("code_challenge_method") != "S256" ||
		!strings.Contains(authorizationURL.Query().Get("scope"), googleMailScope) ||
		!strings.Contains(authorizationURL.Query().Get("scope"), googleContactsScope) {
		t.Fatalf("authorization query is %q", authorizationURL.RawQuery)
	}
	wrongBinding, err := randomToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oauth.Complete(t.Context(), start.State, wrongBinding, "code"); !errors.Is(err, errOAuthInvalidState) {
		t.Fatalf("wrong binding error is %v", err)
	}
	result, err := oauth.Complete(t.Context(), start.State, start.Binding, "code")
	if err != nil {
		t.Fatal(err)
	}
	if result.UserID != fixture.userID || result.AccountID != fixture.accountID || result.Address != "owner@example.com" {
		t.Fatalf("OAuth result is %#v", result)
	}
	var encrypted []byte
	var providerSubject, avatarURL string
	if err := fixture.store.pool.QueryRow(t.Context(), `SELECT encrypted_credentials, provider_subject
		, avatar_url FROM mail_accounts WHERE id = $1`, fixture.accountID).Scan(&encrypted, &providerSubject, &avatarURL); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encrypted, []byte("access-secret")) || providerSubject != "google-subject-1" || avatarURL != "https://lh3.googleusercontent.com/owner" {
		t.Fatal("Google credentials were not stored safely")
	}
	var credentials GoogleCredentials
	if err := cipher.Decrypt(encrypted, &credentials); err != nil || credentials.RefreshToken != "refresh-secret" {
		t.Fatalf("stored credentials are %#v, error is %v", credentials, err)
	}
	if _, err := oauth.Complete(t.Context(), start.State, start.Binding, "code"); !errors.Is(err, errOAuthInvalidState) {
		t.Fatalf("reused state error is %v", err)
	}
	login, err := oauth.Start(t.Context(), "login", "")
	if err != nil {
		t.Fatal(err)
	}
	loginURL, err := url.Parse(login.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	expectedChallenge = loginURL.Query().Get("code_challenge")
	loginResult, err := oauth.Complete(t.Context(), login.State, login.Binding, "code")
	if err != nil {
		t.Fatal(err)
	}
	if loginResult.UserID != fixture.userID {
		t.Fatalf("login used product user %q", loginResult.UserID)
	}
}
