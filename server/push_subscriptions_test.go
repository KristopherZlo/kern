package main

import (
	"encoding/base64"
	"errors"
	"testing"
)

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
	push := NewPostgresPushSubscriptions(fixture.store.pool, "public-key")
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
