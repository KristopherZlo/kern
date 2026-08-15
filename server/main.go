package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	shutdownContext, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	store, sessions, closeStore, persistence, err := configuredStore(shutdownContext)
	if err != nil {
		logger.Error("store setup failed", "error", err)
		os.Exit(1)
	}
	defer closeStore()
	address := os.Getenv("KERN_SERVER_ADDRESS")
	if address == "" {
		address = "127.0.0.1:8080"
	}
	server := &http.Server{
		Addr: address,
		Handler: NewAPI(store, sessions, APIOptions{
			AllowDevelopmentAuth: os.Getenv("KERN_ENV") == "development",
			SecureCookies:        os.Getenv("KERN_ENV") == "production",
		}, logger),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		<-shutdownContext.Done()
		context, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(context); err != nil {
			logger.Error("server shutdown failed", "error", err)
		}
	}()
	logger.Info("development API started", "address", address, "persistence", persistence)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func configuredStore(ctx context.Context) (Store, *SessionManager, func(), string, error) {
	environment := os.Getenv("KERN_ENV")
	if environment != "development" && environment != "production" {
		return nil, nil, nil, "", errors.New("KERN_ENV must be development or production")
	}
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		if environment == "production" {
			return nil, nil, nil, "", errors.New("DATABASE_URL is required in production")
		}
		return NewMemoryStore(), NewMemorySessionManager(), func() {}, "memory", nil
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, nil, nil, "", fmt.Errorf("parse DATABASE_URL: %w", err)
	}
	config.MaxConns = 10
	config.MinConns = 0
	config.MaxConnIdleTime = 5 * time.Minute
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, nil, nil, "", fmt.Errorf("open database: %w", err)
	}
	closePool := func() { pool.Close() }
	if err := pool.Ping(ctx); err != nil {
		closePool()
		return nil, nil, nil, "", fmt.Errorf("connect to database: %w", err)
	}
	if err := RunMigrations(ctx, pool); err != nil {
		closePool()
		return nil, nil, nil, "", err
	}
	store := NewPostgresStore(pool)
	if environment == "development" {
		if err := store.EnsureUser(ctx, developmentUserID, "development@kern.local"); err != nil {
			closePool()
			return nil, nil, nil, "", err
		}
	}
	return store, NewPostgresSessionManager(pool), closePool, "postgresql", nil
}
