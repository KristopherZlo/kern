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

func TestMicrosoftOAuthConnectsAccountWithProviderBoundState(t *testing.T) {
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
			if base64.RawURLEncoding.EncodeToString(challenge[:]) != expectedChallenge || request.Form.Get("scope") != microsoftScopes {
				t.Error("Microsoft token request did not contain PKCE and the requested scopes")
				writer.WriteHeader(http.StatusBadRequest)
				return
			}
			writer.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"access_token": "microsoft-access", "refresh_token": "microsoft-refresh", "token_type": "Bearer",
				"scope": microsoftScopes, "expires_in": 3600,
			})
		case "/me":
			if request.Header.Get("Authorization") != "Bearer microsoft-access" {
				writer.WriteHeader(http.StatusUnauthorized)
				return
			}
			writer.Header().Set("Content-Type", "application/json")
			_, _ = writer.Write([]byte(`{"id":"microsoft-subject-1","displayName":"Outlook Owner","mail":"outlook@example.com","userPrincipalName":"outlook@example.com"}`))
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer provider.Close()
	cipher, err := NewCredentialCipher(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	oauth, err := NewMicrosoftOAuth(fixture.store.pool, cipher, MicrosoftOAuthConfig{
		ClientID: "client-id", ClientSecret: "client-secret", RedirectURL: provider.URL + "/callback", AppURL: provider.URL,
		AuthURL: provider.URL + "/authorize", TokenURL: provider.URL + "/token", GraphURL: provider.URL,
	})
	if err != nil {
		t.Fatal(err)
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
	if authorizationURL.Query().Get("scope") != microsoftScopes || authorizationURL.Query().Get("code_challenge_method") != "S256" {
		t.Fatalf("authorization query is %q", authorizationURL.RawQuery)
	}
	google, err := NewGoogleOAuth(fixture.store.pool, cipher, GoogleOAuthConfig{
		ClientID: "google-client", ClientSecret: "google-secret", RedirectURL: provider.URL + "/google-callback", AppURL: provider.URL,
		AuthURL: provider.URL + "/authorize", TokenURL: provider.URL + "/token", UserInfoURL: provider.URL + "/userinfo",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := google.Complete(t.Context(), start.State, start.Binding, "code"); !errors.Is(err, errOAuthInvalidState) {
		t.Fatalf("Google consumed Microsoft state with error %v", err)
	}
	result, err := oauth.Complete(t.Context(), start.State, start.Binding, "code")
	if err != nil {
		t.Fatal(err)
	}
	if result.Address != "outlook@example.com" || result.AccountID == "" || result.UserID != fixture.userID {
		t.Fatalf("Microsoft OAuth result is %#v", result)
	}
	var encrypted []byte
	var providerName, subject string
	if err := fixture.store.pool.QueryRow(t.Context(), `SELECT provider, provider_subject, encrypted_credentials
		FROM mail_accounts WHERE id::text = $1`, result.AccountID).Scan(&providerName, &subject, &encrypted); err != nil {
		t.Fatal(err)
	}
	var credentials GoogleCredentials
	if err := cipher.Decrypt(encrypted, &credentials); err != nil || providerName != "microsoft" || subject != "microsoft-subject-1" ||
		credentials.RefreshToken != "microsoft-refresh" || bytes.Contains(encrypted, []byte("microsoft-access")) {
		t.Fatalf("stored Microsoft account provider=%q subject=%q credentials=%#v error=%v", providerName, subject, credentials, err)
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
	if loginResult.Intent != "login" || loginResult.UserID != fixture.userID {
		t.Fatalf("Microsoft login result is %#v", loginResult)
	}

	sessions := NewPostgresSessionManager(fixture.store.pool)
	api := NewAPI(fixture.store, sessions, nil, APIOptions{Microsoft: oauth}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	loginRequest := httptest.NewRequest(http.MethodGet, "/api/v1/auth/microsoft/start", nil)
	loginResponse := httptest.NewRecorder()
	api.ServeHTTP(loginResponse, loginRequest)
	if loginResponse.Code != http.StatusSeeOther || !strings.HasPrefix(loginResponse.Header().Get("Location"), provider.URL+"/authorize?") {
		t.Fatalf("Microsoft login start status is %d", loginResponse.Code)
	}
	callbackURL, err := url.Parse(loginResponse.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	expectedChallenge = callbackURL.Query().Get("code_challenge")
	callbackRequest := httptest.NewRequest(http.MethodGet, "/api/v1/auth/microsoft/callback?state="+
		url.QueryEscape(callbackURL.Query().Get("state"))+"&code=route-code", nil)
	callbackRequest.AddCookie(loginResponse.Result().Cookies()[0])
	callbackResponse := httptest.NewRecorder()
	api.ServeHTTP(callbackResponse, callbackRequest)
	if callbackResponse.Code != http.StatusSeeOther {
		t.Fatalf("Microsoft callback status is %d: %s", callbackResponse.Code, callbackResponse.Body.String())
	}
	var hasSession bool
	for _, cookie := range callbackResponse.Result().Cookies() {
		if cookie.Name == sessionCookieName && cookie.Value != "" {
			hasSession = true
		}
	}
	if !hasSession {
		t.Fatal("Microsoft login callback did not create a session")
	}
}
