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
	services, err := configuredServices(shutdownContext)
	if err != nil {
		logger.Error("store setup failed", "error", err)
		os.Exit(1)
	}
	defer services.close()
	address := os.Getenv("KERN_SERVER_ADDRESS")
	if address == "" {
		address = "127.0.0.1:8080"
	}
	server := &http.Server{
		Addr: address,
		Handler: NewAPI(services.store, services.sessions, services.google, APIOptions{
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
	logger.Info("API started", "address", address, "persistence", services.persistence)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

type applicationServices struct {
	store       Store
	sessions    *SessionManager
	google      *GoogleOAuth
	close       func()
	persistence string
}

func configuredServices(ctx context.Context) (applicationServices, error) {
	environment := os.Getenv("KERN_ENV")
	if environment != "development" && environment != "production" {
		return applicationServices{}, errors.New("KERN_ENV must be development or production")
	}
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		if environment == "production" {
			return applicationServices{}, errors.New("DATABASE_URL is required in production")
		}
		if os.Getenv("GOOGLE_OAUTH_CLIENT_ID") != "" {
			return applicationServices{}, errors.New("Google OAuth requires DATABASE_URL")
		}
		return applicationServices{store: NewMemoryStore(), sessions: NewMemorySessionManager(), close: func() {}, persistence: "memory"}, nil
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return applicationServices{}, fmt.Errorf("parse DATABASE_URL: %w", err)
	}
	config.MaxConns = 10
	config.MinConns = 0
	config.MaxConnIdleTime = 5 * time.Minute
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return applicationServices{}, fmt.Errorf("open database: %w", err)
	}
	closePool := func() { pool.Close() }
	if err := pool.Ping(ctx); err != nil {
		closePool()
		return applicationServices{}, fmt.Errorf("connect to database: %w", err)
	}
	if err := RunMigrations(ctx, pool); err != nil {
		closePool()
		return applicationServices{}, err
	}
	store := NewPostgresStore(pool)
	if environment == "development" {
		if err := store.EnsureUser(ctx, developmentUserID, "development@kern.local"); err != nil {
			closePool()
			return applicationServices{}, err
		}
	}
	google, err := configuredGoogleOAuth(pool, environment)
	if err != nil {
		closePool()
		return applicationServices{}, err
	}
	return applicationServices{store: store, sessions: NewPostgresSessionManager(pool), google: google, close: closePool, persistence: "postgresql"}, nil
}

func configuredGoogleOAuth(pool *pgxpool.Pool, environment string) (*GoogleOAuth, error) {
	clientID := os.Getenv("GOOGLE_OAUTH_CLIENT_ID")
	if clientID == "" {
		if environment == "production" {
			return nil, errors.New("GOOGLE_OAUTH_CLIENT_ID is required in production")
		}
		return nil, nil
	}
	cipher, err := NewCredentialCipher(os.Getenv("KERN_CREDENTIAL_KEY"))
	if err != nil {
		return nil, err
	}
	redirectURL := os.Getenv("GOOGLE_OAUTH_REDIRECT_URL")
	appURL := os.Getenv("KERN_APP_URL")
	if environment == "development" {
		if redirectURL == "" {
			redirectURL = "http://127.0.0.1:8080/api/v1/auth/google/callback"
		}
		if appURL == "" {
			appURL = "http://127.0.0.1:5173/"
		}
	}
	return NewGoogleOAuth(pool, cipher, GoogleOAuthConfig{
		ClientID: clientID, ClientSecret: os.Getenv("GOOGLE_OAUTH_CLIENT_SECRET"), RedirectURL: redirectURL, AppURL: appURL,
		RequireHTTPS: environment == "production",
	})
}
