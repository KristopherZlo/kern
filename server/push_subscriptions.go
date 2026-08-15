package main

import (
	"context"
	"crypto/elliptic"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const maxPushSubscriptionsPerUser = 20

type PushConfiguration struct {
	Enabled   bool   `json:"enabled"`
	PublicKey string `json:"publicKey,omitempty"`
}

type PushSubscription struct {
	Endpoint string               `json:"endpoint"`
	Keys     PushSubscriptionKeys `json:"keys"`
}

type PushSubscriptionKeys struct {
	P256DH string `json:"p256dh"`
	Auth   string `json:"auth"`
}

type PushSubscriptions interface {
	Configuration() PushConfiguration
	Save(context.Context, string, string, PushSubscription) error
	Delete(context.Context, string, string) error
}

type PushNotifier interface {
	Trigger(PushNotification)
}

type PushNotification struct {
	UserID         string
	ConversationID string `json:"conversationId"`
	Title          string `json:"title"`
	Subject        string `json:"subject"`
	Account        string `json:"account"`
}

type PushServiceOptions struct {
	PublicKey  string
	PrivateKey string
	Subscriber string
	HTTPClient webpush.HTTPClient
}

type PostgresPushSubscriptions struct {
	pool       *pgxpool.Pool
	publicKey  string
	privateKey string
	subscriber string
	httpClient webpush.HTTPClient
	logger     *slog.Logger
	requests   chan PushNotification
}

func NewPostgresPushSubscriptions(pool *pgxpool.Pool, options PushServiceOptions, logger *slog.Logger) (*PostgresPushSubscriptions, error) {
	options.PublicKey = strings.TrimSpace(options.PublicKey)
	options.PrivateKey = strings.TrimSpace(options.PrivateKey)
	options.Subscriber = strings.TrimSpace(strings.TrimPrefix(options.Subscriber, "mailto:"))
	service := &PostgresPushSubscriptions{pool: pool, publicKey: options.PublicKey, privateKey: options.PrivateKey,
		subscriber: options.Subscriber, httpClient: options.HTTPClient, logger: logger, requests: make(chan PushNotification, 64)}
	if options.PublicKey == "" && options.PrivateKey == "" && options.Subscriber == "" {
		return service, nil
	}
	publicKey, publicError := decodePushKey(options.PublicKey)
	privateKey, privateError := decodePushKey(options.PrivateKey)
	if publicError != nil || privateError != nil || !validVAPIDKeys(publicKey, privateKey) || !validVAPIDSubscriber(options.Subscriber) {
		return nil, errors.New("KERN_VAPID_PUBLIC_KEY, KERN_VAPID_PRIVATE_KEY, and KERN_VAPID_SUBJECT must contain a valid VAPID configuration")
	}
	if service.httpClient == nil {
		service.httpClient = safePushHTTPClient()
	}
	if service.logger == nil {
		service.logger = slog.Default()
	}
	return service, nil
}

func validVAPIDKeys(publicKey, privateKey []byte) bool {
	if len(publicKey) != 65 || len(privateKey) != 32 {
		return false
	}
	publicX, publicY := elliptic.Unmarshal(elliptic.P256(), publicKey)
	if publicX == nil {
		return false
	}
	expectedX, expectedY := elliptic.P256().ScalarBaseMult(privateKey)
	return expectedX != nil && publicX.Cmp(expectedX) == 0 && publicY.Cmp(expectedY) == 0
}

func validVAPIDSubscriber(value string) bool {
	if value == "" || len(value) > 320 {
		return false
	}
	if strings.HasPrefix(value, "https://") {
		parsed, err := url.Parse(value)
		return err == nil && parsed.Host != "" && parsed.User == nil
	}
	address, err := mail.ParseAddress(value)
	return err == nil && address.Address == value
}

func (subscriptions *PostgresPushSubscriptions) Configuration() PushConfiguration {
	if subscriptions == nil {
		return PushConfiguration{}
	}
	return PushConfiguration{Enabled: subscriptions.pool != nil && subscriptions.publicKey != "" && subscriptions.privateKey != "" && subscriptions.subscriber != "", PublicKey: subscriptions.publicKey}
}

func (subscriptions *PostgresPushSubscriptions) Trigger(notification PushNotification) {
	if !subscriptions.Configuration().Enabled {
		return
	}
	select {
	case subscriptions.requests <- notification:
	default:
		subscriptions.logger.Warn("push notification queue is full")
	}
}

func (subscriptions *PostgresPushSubscriptions) Run(ctx context.Context) {
	if !subscriptions.Configuration().Enabled {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case notification := <-subscriptions.requests:
			if err := subscriptions.deliver(ctx, notification); err != nil && !errors.Is(err, context.Canceled) {
				subscriptions.logger.Warn("push notification delivery failed", "error", err)
			}
		}
	}
}

func (subscriptions *PostgresPushSubscriptions) Save(ctx context.Context, userID, sessionID string, subscription PushSubscription) error {
	if !subscriptions.Configuration().Enabled {
		return errNotConfigured
	}
	if err := validatePushSubscription(subscription); err != nil {
		return err
	}
	transaction, err := subscriptions.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("start push subscription save: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	if _, err := transaction.Exec(ctx, `INSERT INTO push_subscriptions (
		user_id, device_session_id, endpoint, p256dh, auth_secret
	) VALUES ($1, $2, $3, $4, $5)
	ON CONFLICT (endpoint) DO UPDATE SET user_id = EXCLUDED.user_id, device_session_id = EXCLUDED.device_session_id,
		p256dh = EXCLUDED.p256dh, auth_secret = EXCLUDED.auth_secret, updated_at = now()`,
		userID, sessionID, subscription.Endpoint, subscription.Keys.P256DH, subscription.Keys.Auth); err != nil {
		return fmt.Errorf("save push subscription: %w", err)
	}
	if _, err := transaction.Exec(ctx, `DELETE FROM push_subscriptions WHERE id IN (
		SELECT id FROM push_subscriptions WHERE user_id = $1 ORDER BY updated_at DESC, id OFFSET $2
	)`, userID, maxPushSubscriptionsPerUser); err != nil {
		return fmt.Errorf("limit push subscriptions: %w", err)
	}
	if err := transaction.Commit(ctx); err != nil {
		return fmt.Errorf("commit push subscription: %w", err)
	}
	return nil
}

func (subscriptions *PostgresPushSubscriptions) deliver(ctx context.Context, notification PushNotification) error {
	var muted, spam bool
	err := subscriptions.pool.QueryRow(ctx, `SELECT muted, spam FROM conversations WHERE user_id = $1 AND id::text = $2`,
		notification.UserID, notification.ConversationID).Scan(&muted, &spam)
	if errors.Is(err, pgx.ErrNoRows) || muted || spam {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check push conversation: %w", err)
	}
	rows, err := subscriptions.pool.Query(ctx, `SELECT p.endpoint, p.p256dh, p.auth_secret
		FROM push_subscriptions p JOIN device_sessions s ON s.id = p.device_session_id
		WHERE p.user_id = $1 AND s.revoked_at IS NULL AND s.expires_at > now()
		ORDER BY p.updated_at DESC LIMIT $2`, notification.UserID, maxPushSubscriptionsPerUser)
	if err != nil {
		return fmt.Errorf("list push subscriptions: %w", err)
	}
	defer rows.Close()
	records := make([]PushSubscription, 0)
	for rows.Next() {
		var subscription PushSubscription
		if err := rows.Scan(&subscription.Endpoint, &subscription.Keys.P256DH, &subscription.Keys.Auth); err != nil {
			return fmt.Errorf("scan push subscription: %w", err)
		}
		records = append(records, subscription)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list push subscriptions: %w", err)
	}
	payload, err := json.Marshal(map[string]string{
		"title": truncatePushText(notification.Title, 120), "body": pushBody(notification),
		"conversationId": notification.ConversationID,
	})
	if err != nil {
		return fmt.Errorf("encode push notification: %w", err)
	}
	for _, subscription := range records {
		response, err := webpush.SendNotificationWithContext(ctx, payload, &webpush.Subscription{
			Endpoint: subscription.Endpoint,
			Keys:     webpush.Keys{P256dh: subscription.Keys.P256DH, Auth: subscription.Keys.Auth},
		}, &webpush.Options{HTTPClient: subscriptions.httpClient, Subscriber: subscriptions.subscriber,
			VAPIDPublicKey: subscriptions.publicKey, VAPIDPrivateKey: subscriptions.privateKey, TTL: 24 * 60 * 60})
		if err != nil {
			subscriptions.logger.Warn("push endpoint request failed")
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
		_ = response.Body.Close()
		if response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusGone {
			if err := subscriptions.Delete(ctx, notification.UserID, subscription.Endpoint); err != nil {
				subscriptions.logger.Warn("expired push subscription removal failed", "error", err)
			}
			continue
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			subscriptions.logger.Warn("push endpoint rejected notification", "status", response.StatusCode)
		}
	}
	return nil
}

func safePushHTTPClient() *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, errors.New("push endpoint address is invalid")
			}
			addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, errors.New("push endpoint host cannot be resolved")
			}
			for _, address := range addresses {
				if !address.IP.IsGlobalUnicast() || address.IP.IsPrivate() || address.IP.IsLoopback() || address.IP.IsLinkLocalUnicast() {
					continue
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort(address.IP.String(), port))
			}
			return nil, errors.New("push endpoint does not resolve to a public address")
		},
		ForceAttemptHTTP2: true, MaxIdleConns: 20, IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: 5 * time.Second,
	}
	return &http.Client{Transport: transport, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

func pushBody(notification PushNotification) string {
	subject := strings.TrimSpace(notification.Subject)
	if subject == "" {
		subject = "No subject"
	}
	if account := strings.TrimSpace(notification.Account); account != "" {
		subject += " · " + account
	}
	return truncatePushText(subject, 180)
}

func truncatePushText(value string, limit int) string {
	characters := []rune(strings.TrimSpace(value))
	if len(characters) <= limit {
		return string(characters)
	}
	return string(characters[:limit-1]) + "…"
}

func (subscriptions *PostgresPushSubscriptions) Delete(ctx context.Context, userID, endpoint string) error {
	if !subscriptions.Configuration().Enabled {
		return errNotConfigured
	}
	if len(endpoint) == 0 || len(endpoint) > 2048 {
		return errInvalid
	}
	if _, err := subscriptions.pool.Exec(ctx, `DELETE FROM push_subscriptions WHERE user_id = $1 AND endpoint = $2`, userID, endpoint); err != nil {
		return fmt.Errorf("delete push subscription: %w", err)
	}
	return nil
}

func validatePushSubscription(subscription PushSubscription) error {
	if len(subscription.Endpoint) == 0 || len(subscription.Endpoint) > 2048 || len(subscription.Keys.P256DH) > 256 || len(subscription.Keys.Auth) > 128 {
		return errInvalid
	}
	endpoint, err := url.Parse(subscription.Endpoint)
	if err != nil || endpoint.Scheme != "https" || endpoint.Host == "" || endpoint.User != nil {
		return errInvalid
	}
	p256dh, err := decodePushKey(subscription.Keys.P256DH)
	if err != nil || len(p256dh) != 65 || p256dh[0] != 4 {
		return errInvalid
	}
	auth, err := decodePushKey(subscription.Keys.Auth)
	if err != nil || len(auth) < 16 || len(auth) > 32 {
		return errInvalid
	}
	return nil
}

func decodePushKey(value string) ([]byte, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err == nil {
		return decoded, nil
	}
	decoded, paddedErr := base64.URLEncoding.DecodeString(value)
	if paddedErr != nil {
		return nil, errors.Join(err, paddedErr)
	}
	return decoded, nil
}
