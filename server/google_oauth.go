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
	"net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	googleAuthorizationEndpoint = "https://accounts.google.com/o/oauth2/v2/auth"
	googleTokenEndpoint         = "https://oauth2.googleapis.com/token"
	googleUserInfoEndpoint      = "https://openidconnect.googleapis.com/v1/userinfo"
	googleMailScope             = "https://www.googleapis.com/auth/gmail.modify"
	googleContactsScope         = "https://www.googleapis.com/auth/contacts.readonly"
	oauthStateLifetime          = 10 * time.Minute
)

var (
	errOAuthInvalidState = errors.New("invalid OAuth state")
	errOAuthProvider     = errors.New("OAuth provider request failed")
	errOAuthIdentity     = errors.New("OAuth identity is invalid")
)

type GoogleOAuthConfig struct {
	ClientID     string
	ClientSecret string
	RedirectURL  string
	AppURL       string
	AuthURL      string
	TokenURL     string
	UserInfoURL  string
	HTTPClient   *http.Client
	RequireHTTPS bool
}

type GoogleOAuth struct {
	pool   *pgxpool.Pool
	cipher *CredentialCipher
	config GoogleOAuthConfig
}

type OAuthStart struct {
	AuthorizationURL string
	State            string
	Binding          string
}

type GoogleCredentials struct {
	AccessToken  string    `json:"accessToken"`
	RefreshToken string    `json:"refreshToken"`
	TokenType    string    `json:"tokenType"`
	Scope        string    `json:"scope"`
	ExpiresAt    time.Time `json:"expiresAt"`
}

type GoogleOAuthResult struct {
	Intent    string
	UserID    string
	AccountID string
	Address   string
}

func NewGoogleOAuth(pool *pgxpool.Pool, cipher *CredentialCipher, config GoogleOAuthConfig) (*GoogleOAuth, error) {
	config.ClientID = strings.TrimSpace(config.ClientID)
	config.ClientSecret = strings.TrimSpace(config.ClientSecret)
	config.RedirectURL = strings.TrimSpace(config.RedirectURL)
	config.AppURL = strings.TrimSpace(config.AppURL)
	if config.ClientID == "" || config.ClientSecret == "" || config.RedirectURL == "" || config.AppURL == "" {
		return nil, errors.New("Google OAuth configuration is incomplete")
	}
	if pool == nil || cipher == nil {
		return nil, errors.New("Google OAuth requires PostgreSQL and credential encryption")
	}
	if config.AuthURL == "" {
		config.AuthURL = googleAuthorizationEndpoint
	}
	if config.TokenURL == "" {
		config.TokenURL = googleTokenEndpoint
	}
	if config.UserInfoURL == "" {
		config.UserInfoURL = googleUserInfoEndpoint
	}
	if config.HTTPClient == nil {
		config.HTTPClient = &http.Client{Timeout: 15 * time.Second}
	}
	for _, rawURL := range []string{config.RedirectURL, config.AppURL, config.AuthURL, config.TokenURL, config.UserInfoURL} {
		parsed, err := url.Parse(rawURL)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" || (config.RequireHTTPS && parsed.Scheme != "https") {
			return nil, errors.New("Google OAuth contains an invalid URL")
		}
	}
	return &GoogleOAuth{pool: pool, cipher: cipher, config: config}, nil
}

func (oauth *GoogleOAuth) Start(ctx context.Context, intent, userID string) (OAuthStart, error) {
	if intent != "login" && intent != "add_account" {
		return OAuthStart{}, errInvalid
	}
	if (intent == "login" && userID != "") || (intent == "add_account" && userID == "") {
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
	) VALUES ($1, $2, $3, $4, $5, $6, 'google')`, stateHash[:], bindingHash[:], encryptedVerifier, intent, databaseUserID,
		time.Now().UTC().Add(oauthStateLifetime)); err != nil {
		return OAuthStart{}, fmt.Errorf("store OAuth state: %w", err)
	}
	challengeHash := sha256.Sum256([]byte(verifier))
	parameters := url.Values{
		"client_id":              {oauth.config.ClientID},
		"redirect_uri":           {oauth.config.RedirectURL},
		"response_type":          {"code"},
		"scope":                  {strings.Join([]string{"openid", "email", "profile", googleMailScope, googleContactsScope}, " ")},
		"state":                  {state},
		"access_type":            {"offline"},
		"include_granted_scopes": {"true"},
		"prompt":                 {"consent"},
		"code_challenge":         {base64.RawURLEncoding.EncodeToString(challengeHash[:])},
		"code_challenge_method":  {"S256"},
	}
	return OAuthStart{AuthorizationURL: oauth.config.AuthURL + "?" + parameters.Encode(), State: state, Binding: binding}, nil
}

func (oauth *GoogleOAuth) Complete(ctx context.Context, state, binding, code string) (GoogleOAuthResult, error) {
	if !validOAuthToken(state) || !validOAuthToken(binding) || strings.TrimSpace(code) == "" {
		return GoogleOAuthResult{}, errOAuthInvalidState
	}
	stateHash := sha256.Sum256([]byte(state))
	bindingHash := sha256.Sum256([]byte(binding))
	var intent, userID string
	var encryptedVerifier []byte
	err := oauth.pool.QueryRow(ctx, `DELETE FROM oauth_states
		WHERE state_hash = $1 AND binding_hash = $2 AND expires_at > now() AND provider = 'google'
		RETURNING intent, COALESCE(user_id::text, ''), encrypted_verifier`, stateHash[:], bindingHash[:]).Scan(
		&intent, &userID, &encryptedVerifier,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return GoogleOAuthResult{}, errOAuthInvalidState
	}
	if err != nil {
		return GoogleOAuthResult{}, fmt.Errorf("consume OAuth state: %w", err)
	}
	var verifier struct {
		Verifier string `json:"verifier"`
	}
	if err := oauth.cipher.Decrypt(encryptedVerifier, &verifier); err != nil || !validOAuthToken(verifier.Verifier) {
		return GoogleOAuthResult{}, errOAuthInvalidState
	}
	credentials, err := oauth.exchangeCode(ctx, code, verifier.Verifier)
	if err != nil {
		return GoogleOAuthResult{}, err
	}
	if !containsString(strings.Fields(credentials.Scope), googleMailScope) {
		return GoogleOAuthResult{}, fmt.Errorf("%w: Gmail access was not granted", errOAuthProvider)
	}
	identity, err := oauth.userInfo(ctx, credentials.AccessToken)
	if err != nil {
		return GoogleOAuthResult{}, err
	}
	if !identity.EmailVerified || identity.Subject == "" || !validIdentityAddress(identity.Email) {
		return GoogleOAuthResult{}, errOAuthIdentity
	}
	identity.Email = strings.ToLower(strings.TrimSpace(identity.Email))
	if intent == "login" {
		userID, err = oauth.resolveLoginUser(ctx, identity)
		if err != nil {
			return GoogleOAuthResult{}, err
		}
		if err := ensurePostgresUser(ctx, oauth.pool, userID, identity.Email); err != nil {
			return GoogleOAuthResult{}, err
		}
	}
	accountID, err := oauth.saveAccount(ctx, userID, identity, &credentials)
	if err != nil {
		return GoogleOAuthResult{}, err
	}
	return GoogleOAuthResult{Intent: intent, UserID: userID, AccountID: accountID, Address: identity.Email}, nil
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func (oauth *GoogleOAuth) resolveLoginUser(ctx context.Context, identity googleIdentity) (string, error) {
	var userID string
	err := oauth.pool.QueryRow(ctx, `SELECT user_id::text FROM mail_accounts
		WHERE provider = 'google' AND provider_subject = $1`, identity.Subject).Scan(&userID)
	if err == nil {
		return userID, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("find product account: %w", err)
	}
	err = oauth.pool.QueryRow(ctx, "SELECT id::text FROM users WHERE email = $1", identity.Email).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		if err := oauth.pool.QueryRow(ctx, `INSERT INTO users (email) VALUES ($1)
			ON CONFLICT (email) DO UPDATE SET email = EXCLUDED.email RETURNING id::text`, identity.Email).Scan(&userID); err != nil {
			return "", fmt.Errorf("create product account: %w", err)
		}
		return userID, nil
	}
	if err != nil {
		return "", fmt.Errorf("find product account email: %w", err)
	}
	var hasGoogleIdentity bool
	if err := oauth.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM mail_accounts WHERE user_id = $1 AND provider = 'google' AND provider_subject IS NOT NULL
	)`, userID).Scan(&hasGoogleIdentity); err != nil {
		return "", fmt.Errorf("check product account identity: %w", err)
	}
	if hasGoogleIdentity {
		return "", errOAuthIdentity
	}
	return userID, nil
}

func validOAuthToken(value string) bool {
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	return err == nil && len(decoded) == 32
}

func (oauth *GoogleOAuth) exchangeCode(ctx context.Context, code, verifier string) (GoogleCredentials, error) {
	form := url.Values{
		"code":          {code},
		"client_id":     {oauth.config.ClientID},
		"client_secret": {oauth.config.ClientSecret},
		"redirect_uri":  {oauth.config.RedirectURL},
		"grant_type":    {"authorization_code"},
		"code_verifier": {verifier},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, oauth.config.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return GoogleCredentials{}, fmt.Errorf("create Google token request: %w", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := oauth.config.HTTPClient.Do(request)
	if err != nil {
		return GoogleCredentials{}, fmt.Errorf("%w: token endpoint", errOAuthProvider)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
		return GoogleCredentials{}, fmt.Errorf("%w: token endpoint returned %d", errOAuthProvider, response.StatusCode)
	}
	var token struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		Scope        string `json:"scope"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&token); err != nil || token.AccessToken == "" ||
		token.ExpiresIn <= 0 || !strings.EqualFold(token.TokenType, "Bearer") {
		return GoogleCredentials{}, fmt.Errorf("%w: invalid token response", errOAuthProvider)
	}
	return GoogleCredentials{AccessToken: token.AccessToken, RefreshToken: token.RefreshToken, TokenType: token.TokenType,
		Scope: token.Scope, ExpiresAt: time.Now().UTC().Add(time.Duration(token.ExpiresIn) * time.Second)}, nil
}

type googleIdentity struct {
	Subject       string `json:"sub"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	Name          string `json:"name"`
	Picture       string `json:"picture"`
}

func (oauth *GoogleOAuth) userInfo(ctx context.Context, accessToken string) (googleIdentity, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, oauth.config.UserInfoURL, nil)
	if err != nil {
		return googleIdentity{}, fmt.Errorf("create Google identity request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+accessToken)
	response, err := oauth.config.HTTPClient.Do(request)
	if err != nil {
		return googleIdentity{}, fmt.Errorf("%w: identity endpoint", errOAuthProvider)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
		return googleIdentity{}, fmt.Errorf("%w: identity endpoint returned %d", errOAuthProvider, response.StatusCode)
	}
	var identity googleIdentity
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&identity); err != nil {
		return googleIdentity{}, fmt.Errorf("%w: invalid identity response", errOAuthProvider)
	}
	return identity, nil
}

func validIdentityAddress(address string) bool {
	normalized := strings.ToLower(strings.TrimSpace(address))
	parsed, err := mail.ParseAddress(normalized)
	return err == nil && strings.EqualFold(parsed.Address, normalized)
}

func (oauth *GoogleOAuth) saveAccount(ctx context.Context, userID string, identity googleIdentity, credentials *GoogleCredentials) (string, error) {
	var previousEncrypted []byte
	err := oauth.pool.QueryRow(ctx, `SELECT encrypted_credentials FROM mail_accounts
		WHERE user_id = $1 AND provider = 'google' AND (provider_subject = $2 OR lower(address) = lower($3))
		ORDER BY provider_subject = $2 DESC LIMIT 1`, userID, identity.Subject, identity.Email).Scan(&previousEncrypted)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("load Google account: %w", err)
	}
	if credentials.RefreshToken == "" && err == nil && len(previousEncrypted) > 0 {
		var previous GoogleCredentials
		if decryptErr := oauth.cipher.Decrypt(previousEncrypted, &previous); decryptErr != nil {
			return "", decryptErr
		}
		credentials.RefreshToken = previous.RefreshToken
	}
	if credentials.RefreshToken == "" {
		return "", fmt.Errorf("%w: refresh token is missing", errOAuthProvider)
	}
	encrypted, err := oauth.cipher.Encrypt(credentials)
	if err != nil {
		return "", err
	}
	transaction, err := oauth.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("start Google account update: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	var accountID string
	err = transaction.QueryRow(ctx, `UPDATE mail_accounts SET address = $3, display_name = $4,
		encrypted_credentials = $5, avatar_url = $6 WHERE user_id = $1 AND provider = 'google' AND provider_subject = $2
		RETURNING id::text`, userID, identity.Subject, identity.Email, identity.Name, encrypted, safeGoogleAvatarURL(identity.Picture)).Scan(&accountID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = transaction.QueryRow(ctx, `INSERT INTO mail_accounts (
			user_id, provider, address, display_name, encrypted_credentials, provider_subject, is_default_sender,
			avatar_url
		) VALUES ($1, 'google', $2, $3, $4, $5,
			NOT EXISTS (SELECT 1 FROM mail_accounts WHERE user_id = $1), $6)
		ON CONFLICT (user_id, address) DO UPDATE SET display_name = EXCLUDED.display_name,
			encrypted_credentials = EXCLUDED.encrypted_credentials, provider_subject = EXCLUDED.provider_subject,
			avatar_url = EXCLUDED.avatar_url
		WHERE mail_accounts.provider = 'google' AND
			(mail_accounts.provider_subject IS NULL OR mail_accounts.provider_subject = EXCLUDED.provider_subject)
		RETURNING id::text`, userID, identity.Email, identity.Name, encrypted, identity.Subject, safeGoogleAvatarURL(identity.Picture)).Scan(&accountID)
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", errOAuthIdentity
		}
		return "", fmt.Errorf("save Google account: %w", err)
	}
	if err := transaction.Commit(ctx); err != nil {
		return "", fmt.Errorf("commit Google account: %w", err)
	}
	_, _ = oauth.pool.Exec(ctx, `UPDATE provider_sync_states SET contact_photos_synced_at = NULL WHERE mail_account_id = $1`, accountID)
	return accountID, nil
}

func safeGoogleAvatarURL(value string) string {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.Scheme != "https" {
		return ""
	}
	host := strings.ToLower(parsed.Hostname())
	if host != "googleusercontent.com" && !strings.HasSuffix(host, ".googleusercontent.com") && host != "ggpht.com" && !strings.HasSuffix(host, ".ggpht.com") {
		return ""
	}
	return parsed.String()
}
