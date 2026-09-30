package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	microsoftAuthorizationEndpoint = "https://login.microsoftonline.com/common/oauth2/v2.0/authorize"
	microsoftTokenEndpoint         = "https://login.microsoftonline.com/common/oauth2/v2.0/token"
	microsoftGraphEndpoint         = "https://graph.microsoft.com/v1.0"
	microsoftScopes                = "openid profile email offline_access User.Read Mail.ReadWrite Mail.Send"
)

type MicrosoftOAuthConfig struct {
	ClientID     string
	ClientSecret string
	RedirectURL  string
	AppURL       string
	AuthURL      string
	TokenURL     string
	GraphURL     string
	HTTPClient   *http.Client
	RequireHTTPS bool
}

type MicrosoftOAuth struct {
	pool   *pgxpool.Pool
	cipher *CredentialCipher
	config MicrosoftOAuthConfig
}

type microsoftIdentity struct {
	ID                string `json:"id"`
	DisplayName       string `json:"displayName"`
	Mail              string `json:"mail"`
	UserPrincipalName string `json:"userPrincipalName"`
}

func NewMicrosoftOAuth(pool *pgxpool.Pool, cipher *CredentialCipher, config MicrosoftOAuthConfig) (*MicrosoftOAuth, error) {
	config.ClientID = strings.TrimSpace(config.ClientID)
	config.ClientSecret = strings.TrimSpace(config.ClientSecret)
	config.RedirectURL = strings.TrimSpace(config.RedirectURL)
	config.AppURL = strings.TrimSpace(config.AppURL)
	if pool == nil || cipher == nil || config.ClientID == "" || config.ClientSecret == "" || config.RedirectURL == "" || config.AppURL == "" {
		return nil, errors.New("Microsoft OAuth configuration is incomplete")
	}
	if config.AuthURL == "" {
		config.AuthURL = microsoftAuthorizationEndpoint
	}
	if config.TokenURL == "" {
		config.TokenURL = microsoftTokenEndpoint
	}
	if config.GraphURL == "" {
		config.GraphURL = microsoftGraphEndpoint
	}
	if config.HTTPClient == nil {
		config.HTTPClient = &http.Client{Timeout: 15 * time.Second}
	}
	for _, rawURL := range []string{config.RedirectURL, config.AppURL, config.AuthURL, config.TokenURL, config.GraphURL} {
		parsed, err := url.Parse(rawURL)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" || (config.RequireHTTPS && parsed.Scheme != "https") {
			return nil, errors.New("Microsoft OAuth contains an invalid URL")
		}
	}
	config.GraphURL = strings.TrimRight(config.GraphURL, "/")
	return &MicrosoftOAuth{pool: pool, cipher: cipher, config: config}, nil
}

func (oauth *MicrosoftOAuth) Start(ctx context.Context, intent, userID string) (OAuthStart, error) {
	if intent != "login" && intent != "add_account" {
		return OAuthStart{}, errInvalid
	}
	if (intent == "login" && userID != "") || (intent == "add_account" && strings.TrimSpace(userID) == "") {
		return OAuthStart{}, errInvalid
	}
	state, err := randomToken()
	if err != nil {
		return OAuthStart{}, err
	}
	binding, err := randomToken()
	if err != nil {
		return OAuthStart{}, err
	}
	verifier, err := randomToken()
	if err != nil {
		return OAuthStart{}, err
	}
	encryptedVerifier, err := oauth.cipher.Encrypt(struct {
		Verifier string `json:"verifier"`
	}{Verifier: verifier})
	if err != nil {
		return OAuthStart{}, err
	}
	stateHash := sha256.Sum256([]byte(state))
	bindingHash := sha256.Sum256([]byte(binding))
	if _, err := oauth.pool.Exec(ctx, "DELETE FROM oauth_states WHERE expires_at <= now()"); err != nil {
		return OAuthStart{}, fmt.Errorf("clear expired OAuth states: %w", err)
	}
	var databaseUserID any
	if userID != "" {
		databaseUserID = userID
	}
	if _, err := oauth.pool.Exec(ctx, `INSERT INTO oauth_states (
		state_hash, binding_hash, encrypted_verifier, intent, user_id, expires_at, provider
	) VALUES ($1, $2, $3, $4, $5, $6, 'microsoft')`, stateHash[:], bindingHash[:], encryptedVerifier,
		intent, databaseUserID, time.Now().UTC().Add(oauthStateLifetime)); err != nil {
		return OAuthStart{}, fmt.Errorf("store Microsoft OAuth state: %w", err)
	}
	challengeHash := sha256.Sum256([]byte(verifier))
	parameters := url.Values{
		"client_id":             {oauth.config.ClientID},
		"redirect_uri":          {oauth.config.RedirectURL},
		"response_type":         {"code"},
		"response_mode":         {"query"},
		"scope":                 {microsoftScopes},
		"state":                 {state},
		"prompt":                {"select_account"},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challengeHash[:])},
		"code_challenge_method": {"S256"},
	}
	return OAuthStart{AuthorizationURL: oauth.config.AuthURL + "?" + parameters.Encode(), State: state, Binding: binding}, nil
}

func (oauth *MicrosoftOAuth) Complete(ctx context.Context, state, binding, code string) (OAuthResult, error) {
	if !validOAuthToken(state) || !validOAuthToken(binding) || strings.TrimSpace(code) == "" {
		return OAuthResult{}, errOAuthInvalidState
	}
	stateHash := sha256.Sum256([]byte(state))
	bindingHash := sha256.Sum256([]byte(binding))
	var intent, userID string
	var encryptedVerifier []byte
	err := oauth.pool.QueryRow(ctx, `DELETE FROM oauth_states
		WHERE state_hash = $1 AND binding_hash = $2 AND expires_at > now() AND provider = 'microsoft'
		RETURNING intent, COALESCE(user_id::text, ''), encrypted_verifier`, stateHash[:], bindingHash[:]).Scan(&intent, &userID, &encryptedVerifier)
	if errors.Is(err, pgx.ErrNoRows) {
		return OAuthResult{}, errOAuthInvalidState
	}
	if err != nil {
		return OAuthResult{}, fmt.Errorf("consume Microsoft OAuth state: %w", err)
	}
	var verifier struct {
		Verifier string `json:"verifier"`
	}
	if err := oauth.cipher.Decrypt(encryptedVerifier, &verifier); err != nil || !validOAuthToken(verifier.Verifier) {
		return OAuthResult{}, errOAuthInvalidState
	}
	credentials, err := oauth.exchangeCode(ctx, code, verifier.Verifier)
	if err != nil {
		return OAuthResult{}, err
	}
	if !microsoftScopeGranted(credentials.Scope, "Mail.ReadWrite") || !microsoftScopeGranted(credentials.Scope, "Mail.Send") {
		return OAuthResult{}, fmt.Errorf("%w: Microsoft mail access was not granted", errOAuthProvider)
	}
	identity, err := oauth.userInfo(ctx, credentials.AccessToken)
	if err != nil {
		return OAuthResult{}, err
	}
	address := strings.ToLower(strings.TrimSpace(identity.Mail))
	if address == "" {
		address = strings.ToLower(strings.TrimSpace(identity.UserPrincipalName))
	}
	if identity.ID == "" || !validIdentityAddress(address) {
		return OAuthResult{}, errOAuthIdentity
	}
	if intent == "login" {
		userID, err = resolveLoginUser(ctx, oauth.pool, "microsoft", identity.ID, address)
		if err != nil {
			return OAuthResult{}, err
		}
		if err := ensurePostgresUser(ctx, oauth.pool, userID, address); err != nil {
			return OAuthResult{}, err
		}
	}
	accountID, err := oauth.saveAccount(ctx, userID, identity, address, &credentials)
	if err != nil {
		return OAuthResult{}, err
	}
	return OAuthResult{Intent: intent, UserID: userID, AccountID: accountID, Address: address}, nil
}

func microsoftScopeGranted(scopes, target string) bool {
	for _, scope := range strings.Fields(scopes) {
		if strings.EqualFold(scope, target) {
			return true
		}
	}
	return false
}

func (oauth *MicrosoftOAuth) exchangeCode(ctx context.Context, code, verifier string) (GoogleCredentials, error) {
	form := url.Values{
		"code": {code}, "client_id": {oauth.config.ClientID}, "client_secret": {oauth.config.ClientSecret},
		"redirect_uri": {oauth.config.RedirectURL}, "grant_type": {"authorization_code"}, "code_verifier": {verifier},
		"scope": {microsoftScopes},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, oauth.config.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return GoogleCredentials{}, fmt.Errorf("create Microsoft token request: %w", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := oauth.config.HTTPClient.Do(request)
	if err != nil {
		return GoogleCredentials{}, fmt.Errorf("%w: Microsoft token endpoint", errOAuthProvider)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
		return GoogleCredentials{}, fmt.Errorf("%w: Microsoft token endpoint returned %d", errOAuthProvider, response.StatusCode)
	}
	var token struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		Scope        string `json:"scope"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&token); err != nil || token.AccessToken == "" ||
		token.RefreshToken == "" || token.ExpiresIn <= 0 || !strings.EqualFold(token.TokenType, "Bearer") {
		return GoogleCredentials{}, fmt.Errorf("%w: invalid Microsoft token response", errOAuthProvider)
	}
	return GoogleCredentials{AccessToken: token.AccessToken, RefreshToken: token.RefreshToken, TokenType: token.TokenType,
		Scope: token.Scope, ExpiresAt: time.Now().UTC().Add(time.Duration(token.ExpiresIn) * time.Second)}, nil
}

func (oauth *MicrosoftOAuth) userInfo(ctx context.Context, accessToken string) (microsoftIdentity, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		oauth.config.GraphURL+"/me?$select=id,displayName,mail,userPrincipalName", nil)
	if err != nil {
		return microsoftIdentity{}, fmt.Errorf("create Microsoft identity request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+accessToken)
	request.Header.Set("Accept", "application/json")
	response, err := oauth.config.HTTPClient.Do(request)
	if err != nil {
		return microsoftIdentity{}, fmt.Errorf("%w: Microsoft identity endpoint", errOAuthProvider)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
		return microsoftIdentity{}, fmt.Errorf("%w: Microsoft identity endpoint returned %d", errOAuthProvider, response.StatusCode)
	}
	var identity microsoftIdentity
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&identity); err != nil {
		return microsoftIdentity{}, fmt.Errorf("%w: invalid Microsoft identity response", errOAuthProvider)
	}
	return identity, nil
}

func (oauth *MicrosoftOAuth) saveAccount(ctx context.Context, userID string, identity microsoftIdentity, address string, credentials *GoogleCredentials) (string, error) {
	var previousEncrypted []byte
	err := oauth.pool.QueryRow(ctx, `SELECT encrypted_credentials FROM mail_accounts
		WHERE user_id = $1 AND provider = 'microsoft' AND (provider_subject = $2 OR lower(address) = lower($3))
		ORDER BY provider_subject = $2 DESC LIMIT 1`, userID, identity.ID, address).Scan(&previousEncrypted)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("load Microsoft account: %w", err)
	}
	if credentials.RefreshToken == "" && err == nil && len(previousEncrypted) > 0 {
		var previous GoogleCredentials
		if decryptErr := oauth.cipher.Decrypt(previousEncrypted, &previous); decryptErr != nil {
			return "", decryptErr
		}
		credentials.RefreshToken = previous.RefreshToken
	}
	if credentials.RefreshToken == "" {
		return "", fmt.Errorf("%w: Microsoft refresh token is missing", errOAuthProvider)
	}
	encrypted, err := oauth.cipher.Encrypt(credentials)
	if err != nil {
		return "", err
	}
	displayName := strings.TrimSpace(identity.DisplayName)
	if displayName == "" {
		displayName = address
	}
	transaction, err := oauth.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("start Microsoft account update: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	var accountID string
	err = transaction.QueryRow(ctx, `UPDATE mail_accounts SET address = $3, display_name = $4,
		encrypted_credentials = $5 WHERE user_id = $1 AND provider = 'microsoft' AND provider_subject = $2
		RETURNING id::text`, userID, identity.ID, address, displayName, encrypted).Scan(&accountID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = transaction.QueryRow(ctx, `INSERT INTO mail_accounts (
			user_id, provider, address, display_name, encrypted_credentials, provider_subject, is_default_sender
		) VALUES ($1, 'microsoft', $2, $3, $4, $5,
			NOT EXISTS (SELECT 1 FROM mail_accounts WHERE user_id = $1))
		ON CONFLICT (user_id, address) DO UPDATE SET display_name = EXCLUDED.display_name,
			encrypted_credentials = EXCLUDED.encrypted_credentials, provider_subject = EXCLUDED.provider_subject
		WHERE mail_accounts.provider = 'microsoft' AND
			(mail_accounts.provider_subject IS NULL OR mail_accounts.provider_subject = EXCLUDED.provider_subject)
		RETURNING id::text`, userID, address, displayName, encrypted, identity.ID).Scan(&accountID)
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", errOAuthIdentity
		}
		return "", fmt.Errorf("save Microsoft account: %w", err)
	}
	if err := transaction.Commit(ctx); err != nil {
		return "", fmt.Errorf("commit Microsoft account: %w", err)
	}
	return accountID, nil
}
