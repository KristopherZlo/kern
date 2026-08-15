package main

import (
	"context"
	"testing"
)

func TestProductionRequiresDatabase(t *testing.T) {
	t.Setenv("KERN_ENV", "production")
	t.Setenv("DATABASE_URL", "")
	if _, _, _, _, err := configuredStore(context.Background()); err == nil {
		t.Fatal("production started without a database")
	}
}

func TestDevelopmentCanUseMemory(t *testing.T) {
	t.Setenv("KERN_ENV", "development")
	t.Setenv("DATABASE_URL", "")
	store, sessions, closeStore, persistence, err := configuredStore(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	if store == nil || sessions == nil || persistence != "memory" {
		t.Fatalf("development persistence is %q", persistence)
	}
}
