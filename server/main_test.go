package main

import (
	"context"
	"testing"
)

func TestProductionRequiresDatabase(t *testing.T) {
	t.Setenv("KERN_ENV", "production")
	t.Setenv("DATABASE_URL", "")
	if _, err := configuredServices(context.Background()); err == nil {
		t.Fatal("production started without a database")
	}
}

func TestDevelopmentCanUseMemory(t *testing.T) {
	t.Setenv("KERN_ENV", "development")
	t.Setenv("DATABASE_URL", "")
	t.Setenv("GOOGLE_OAUTH_CLIENT_ID", "")
	services, err := configuredServices(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer services.close()
	if services.store == nil || services.sessions == nil || services.persistence != "memory" {
		t.Fatalf("development persistence is %q", services.persistence)
	}
}
