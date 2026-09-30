package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	shutdownContext, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	services, err := configuredServices(shutdownContext, logger)
	if err != nil {
		logger.Error("store setup failed", "error", err)
		os.Exit(1)
	}
	defer services.close()
	address := os.Getenv("KERN_SERVER_ADDRESS")
	if address == "" {
		address = "127.0.0.1:8080"
	}
	webRoot := os.Getenv("KERN_WEB_ROOT")
	if os.Getenv("KERN_ENV") == "production" && webRoot == "" {
		logger.Error("web setup failed", "error", "KERN_WEB_ROOT is required in production")
		services.close()
		os.Exit(1)
	}
	handler, err := newWebHandler(NewAPI(services.store, services.sessions, services.google, APIOptions{
		AllowDevelopmentAuth: os.Getenv("KERN_ENV") == "development",
		SecureCookies:        os.Getenv("KERN_ENV") == "production",
		TriggerAccountSync:   services.triggerSync,
		TriggerOutbox:        services.triggerOutbox,
		ProviderActions:      services.providerActions,
		PushSubscriptions:    services.pushSubscriptions,
	}, logger), webRoot)
	if err != nil {
		logger.Error("web setup failed", "error", err)
		services.close()
		os.Exit(1)
	}
	server := &http.Server{
		Addr:              address,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       2 * time.Minute,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       60 * time.Second,
	}
	if services.gmailSyncer != nil {
		go services.gmailSyncer.Run(shutdownContext, syncInterval())
	}
	if services.outboxWorker != nil {
		go services.outboxWorker.Run(shutdownContext)
	}
	if services.providerActions != nil {
		go services.providerActions.Run(shutdownContext)
	}
	if services.pushWorker != nil {
		go services.pushWorker.Run(shutdownContext)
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
	store             Store
	sessions          *SessionManager
	google            *GoogleOAuth
	gmailSyncer       *GmailSyncer
	outboxWorker      *OutboxWorker
	providerActions   *ProviderActions
	pushSubscriptions PushSubscriptions
	pushWorker        *PostgresPushSubscriptions
	triggerSync       func(string)
	triggerOutbox     func()
	close             func()
	persistence       string
}

func configuredServices(ctx context.Context, logger *slog.Logger) (applicationServices, error) {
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
	google, gmail, err := configuredGoogle(pool, environment)
	if err != nil {
		closePool()
		return applicationServices{}, err
	}
	push, err := NewPostgresPushSubscriptions(pool, PushServiceOptions{
		PublicKey: os.Getenv("KERN_VAPID_PUBLIC_KEY"), PrivateKey: os.Getenv("KERN_VAPID_PRIVATE_KEY"), Subscriber: os.Getenv("KERN_VAPID_SUBJECT"),
	}, logger)
	if err != nil {
		closePool()
		return applicationServices{}, err
	}
	services := applicationServices{store: store, sessions: NewPostgresSessionManager(pool), google: google,
		pushSubscriptions: push, pushWorker: push, close: closePool, persistence: "postgresql"}
	if gmail != nil {
		services.gmailSyncer = NewGmailSyncer(pool, gmail, store, logger, push, syncMessageLimit())
		services.outboxWorker = NewOutboxWorker(pool, gmail, store, logger)
		services.providerActions = NewProviderActions(pool, gmail, store, logger)
		services.triggerSync = services.gmailSyncer.Trigger
		services.triggerOutbox = services.outboxWorker.Trigger
	}
	return services, nil
}

func configuredGoogle(pool *pgxpool.Pool, environment string) (*GoogleOAuth, *GmailProvider, error) {
	clientID := os.Getenv("GOOGLE_OAUTH_CLIENT_ID")
	if clientID == "" {
		if environment == "production" {
			return nil, nil, errors.New("GOOGLE_OAUTH_CLIENT_ID is required in production")
		}
		return nil, nil, nil
	}
	cipher, err := NewCredentialCipher(os.Getenv("KERN_CREDENTIAL_KEY"))
	if err != nil {
		return nil, nil, err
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
	google, err := NewGoogleOAuth(pool, cipher, GoogleOAuthConfig{
		ClientID: clientID, ClientSecret: os.Getenv("GOOGLE_OAUTH_CLIENT_SECRET"), RedirectURL: redirectURL, AppURL: appURL,
		RequireHTTPS: environment == "production",
	})
	if err != nil {
		return nil, nil, err
	}
	gmail, err := NewGmailProvider(pool, cipher, GmailConfig{ClientID: clientID,
		ClientSecret: os.Getenv("GOOGLE_OAUTH_CLIENT_SECRET"), RequireHTTPS: environment == "production"})
	if err != nil {
		return nil, nil, err
	}
	return google, gmail, nil
}

func syncInterval() time.Duration {
	if value, err := time.ParseDuration(os.Getenv("KERN_SYNC_INTERVAL")); err == nil && value >= time.Minute {
		return value
	}
	return 2 * time.Minute
}

func syncMessageLimit() int {
	if value, err := strconv.Atoi(os.Getenv("KERN_SYNC_MESSAGE_LIMIT")); err == nil && value > 0 && value <= maxFullSyncMessages {
		return value
	}
	return defaultFullSyncMessages
}
