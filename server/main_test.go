package main

import (
	"context"
	"io"
	"log/slog"
	"testing"
)

func TestSyncMessageLimitRejectsUnsafeBatch(t *testing.T) {
	t.Setenv("KERN_SYNC_MESSAGE_LIMIT", "201")
	if limit := syncMessageLimit(); limit != defaultFullSyncMessages {
		t.Fatalf("unsafe sync limit became %d", limit)
	}
	t.Setenv("KERN_SYNC_MESSAGE_LIMIT", "40")
	if limit := syncMessageLimit(); limit != 40 {
		t.Fatalf("valid sync limit became %d", limit)
	}
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestProductionRequiresDatabase(t *testing.T) {
	t.Setenv("KERN_ENV", "production")
	t.Setenv("DATABASE_URL", "")
	if _, err := configuredServices(context.Background(), testLogger()); err == nil {
		t.Fatal("production started without a database")
	}
}

func TestDevelopmentCanUseMemory(t *testing.T) {
	t.Setenv("KERN_ENV", "development")
	t.Setenv("DATABASE_URL", "")
	t.Setenv("GOOGLE_OAUTH_CLIENT_ID", "")
	services, err := configuredServices(context.Background(), testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer services.close()
	if services.store == nil || services.sessions == nil || services.persistence != "memory" {
		t.Fatalf("development persistence is %q", services.persistence)
	}
}
