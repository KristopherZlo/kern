package main

import (
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	webpush "github.com/SherClockHolmes/webpush-go"
)

func TestPushConfigurationRejectsMismatchedKeys(t *testing.T) {
	_, firstPublic, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	secondPrivate, _, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewPostgresPushSubscriptions(nil, PushServiceOptions{
		PublicKey: firstPublic, PrivateKey: secondPrivate, Subscriber: "push@example.com",
	}, nil); err == nil {
		t.Fatal("mismatched VAPID keys were accepted")
	}
}

func TestPostgresPushSubscriptionLifecycle(t *testing.T) {
	fixture := newPostgresFixture(t)
	ctx := t.Context()
	sessions := NewPostgresSessionManager(fixture.store.pool)
	credentials, err := sessions.Create(ctx, fixture.userID, "Push integration browser")
	if err != nil {
		t.Fatal(err)
	}
	p256dh := make([]byte, 65)
	p256dh[0] = 4
	for index := 1; index < len(p256dh); index++ {
		p256dh[index] = byte(index)
	}
	subscription := PushSubscription{
		Endpoint: "https://push.example.test/one",
		Keys: PushSubscriptionKeys{
			P256DH: base64.RawURLEncoding.EncodeToString(p256dh),
			Auth:   base64.RawURLEncoding.EncodeToString(make([]byte, 16)),
		},
	}
	privateKey, publicKey, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	push, err := NewPostgresPushSubscriptions(fixture.store.pool, PushServiceOptions{
		PublicKey: publicKey, PrivateKey: privateKey, Subscriber: "push@example.com",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := push.Save(ctx, fixture.userID, credentials.Session.ID, subscription); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := fixture.store.pool.QueryRow(ctx, `SELECT count(*) FROM push_subscriptions
		WHERE user_id = $1 AND device_session_id = $2 AND endpoint = $3`, fixture.userID, credentials.Session.ID, subscription.Endpoint).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("stored push subscription count is %d", count)
	}
	if err := push.Save(ctx, fixture.userID, credentials.Session.ID, PushSubscription{Endpoint: "http://insecure.example.test"}); !errors.Is(err, errInvalid) {
		t.Fatalf("insecure endpoint error is %v", err)
	}
	if err := sessions.Revoke(ctx, fixture.userID, credentials.Session.ID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.pool.QueryRow(ctx, `SELECT count(*) FROM push_subscriptions WHERE endpoint = $1`, subscription.Endpoint).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("revoked session kept %d push subscriptions", count)
	}
}

func TestPostgresPushNotificationDelivery(t *testing.T) {
	fixture := newPostgresFixture(t)
	ctx := t.Context()
	sessions := NewPostgresSessionManager(fixture.store.pool)
	credentials, err := sessions.Create(ctx, fixture.userID, "Push delivery browser")
	if err != nil {
		t.Fatal(err)
	}
	_, x, y, err := elliptic.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	if _, err := rand.Read(auth); err != nil {
		t.Fatal(err)
	}
	var requests, responseStatus atomic.Int32
	responseStatus.Store(http.StatusCreated)
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		if request.Header.Get("Content-Encoding") != "aes128gcm" || request.Header.Get("Authorization") == "" {
			t.Errorf("push headers are %#v", request.Header)
		}
		_, _ = io.Copy(io.Discard, request.Body)
		writer.WriteHeader(int(responseStatus.Load()))
	}))
	defer endpoint.Close()
	privateKey, publicKey, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	push, err := NewPostgresPushSubscriptions(fixture.store.pool, PushServiceOptions{
		PublicKey: publicKey, PrivateKey: privateKey, Subscriber: "push@example.com", HTTPClient: endpoint.Client(),
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	subscription := PushSubscription{Endpoint: endpoint.URL, Keys: PushSubscriptionKeys{
		P256DH: base64.RawURLEncoding.EncodeToString(elliptic.Marshal(elliptic.P256(), x, y)),
		Auth:   base64.RawURLEncoding.EncodeToString(auth),
	}}
	if err := push.Save(ctx, fixture.userID, credentials.Session.ID, subscription); err != nil {
		t.Fatal(err)
	}
	notification := PushNotification{UserID: fixture.userID, ConversationID: fixture.conversationID,
		Title: "Alex Example", Subject: "Project status", Account: "owner@example.com"}
	if err := push.deliver(ctx, notification); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 1 {
		t.Fatalf("push request count is %d", requests.Load())
	}
	responseStatus.Store(http.StatusGone)
	if err := push.deliver(ctx, notification); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := fixture.store.pool.QueryRow(ctx, `SELECT count(*) FROM push_subscriptions WHERE endpoint = $1`, subscription.Endpoint).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("expired endpoint count is %d", count)
	}
}
