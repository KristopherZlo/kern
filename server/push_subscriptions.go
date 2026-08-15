package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"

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

type PostgresPushSubscriptions struct {
	pool      *pgxpool.Pool
	publicKey string
}

func NewPostgresPushSubscriptions(pool *pgxpool.Pool, publicKey string) *PostgresPushSubscriptions {
	return &PostgresPushSubscriptions{pool: pool, publicKey: strings.TrimSpace(publicKey)}
}

func (subscriptions *PostgresPushSubscriptions) Configuration() PushConfiguration {
	if subscriptions == nil {
		return PushConfiguration{}
	}
	return PushConfiguration{Enabled: subscriptions.pool != nil && subscriptions.publicKey != "", PublicKey: subscriptions.publicKey}
}

func (subscriptions *PostgresPushSubscriptions) Save(ctx context.Context, userID, sessionID string, subscription PushSubscription) error {
	if subscriptions == nil || subscriptions.pool == nil || subscriptions.publicKey == "" {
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

func (subscriptions *PostgresPushSubscriptions) Delete(ctx context.Context, userID, endpoint string) error {
	if subscriptions == nil || subscriptions.pool == nil || subscriptions.publicKey == "" {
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
