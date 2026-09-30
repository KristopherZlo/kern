package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const sessionLifetime = 30 * 24 * time.Hour

type Session struct {
	ID         string    `json:"id"`
	UserID     string    `json:"-"`
	DeviceName string    `json:"deviceName"`
	ExpiresAt  time.Time `json:"expiresAt"`
	CreatedAt  time.Time `json:"createdAt"`
	Current    bool      `json:"current,omitempty"`
	csrfHash   [sha256.Size]byte
}

type SessionCredentials struct {
	Session   Session
	Token     string
	CSRFToken string
}

type SessionManager struct {
	pool     *pgxpool.Pool
	mu       sync.RWMutex
	sessions map[[sha256.Size]byte]Session
}

func NewMemorySessionManager() *SessionManager {
	return &SessionManager{sessions: make(map[[sha256.Size]byte]Session)}
}

func NewPostgresSessionManager(pool *pgxpool.Pool) *SessionManager {
	return &SessionManager{pool: pool}
}

func (manager *SessionManager) Create(ctx context.Context, userID, deviceName string) (SessionCredentials, error) {
	token, err := randomToken()
	if err != nil {
		return SessionCredentials{}, err
	}
	csrfToken, err := randomToken()
	if err != nil {
		return SessionCredentials{}, err
	}
	tokenHash := sha256.Sum256([]byte(token))
	csrfHash := sha256.Sum256([]byte(csrfToken))
	session := Session{UserID: userID, DeviceName: deviceName, ExpiresAt: time.Now().UTC().Add(sessionLifetime), csrfHash: csrfHash}
	if manager.pool == nil {
		session.ID = newID("session")
		session.CreatedAt = time.Now().UTC()
		manager.mu.Lock()
		manager.sessions[tokenHash] = session
		manager.mu.Unlock()
	} else if err := manager.pool.QueryRow(ctx, `INSERT INTO device_sessions (
		user_id, token_hash, csrf_token_hash, device_name, expires_at
	) VALUES ($1, $2, $3, $4, $5) RETURNING id::text, created_at`,
		userID, tokenHash[:], csrfHash[:], deviceName, session.ExpiresAt).Scan(&session.ID, &session.CreatedAt); err != nil {
		return SessionCredentials{}, fmt.Errorf("create session: %w", err)
	}
	return SessionCredentials{Session: session, Token: token, CSRFToken: csrfToken}, nil
}

func (manager *SessionManager) Find(ctx context.Context, token string) (Session, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(decoded) != 32 {
		return Session{}, errNotFound
	}
	tokenHash := sha256.Sum256([]byte(token))
	if manager.pool == nil {
		manager.mu.RLock()
		record, ok := manager.sessions[tokenHash]
		manager.mu.RUnlock()
		if !ok || !record.ExpiresAt.After(time.Now()) {
			return Session{}, errNotFound
		}
		return record, nil
	}
	var session Session
	var csrfHash []byte
	err = manager.pool.QueryRow(ctx, `SELECT id::text, user_id::text, device_name, expires_at, created_at, csrf_token_hash
		FROM device_sessions WHERE token_hash = $1 AND revoked_at IS NULL AND expires_at > now()`, tokenHash[:]).Scan(
		&session.ID, &session.UserID, &session.DeviceName, &session.ExpiresAt, &session.CreatedAt, &csrfHash,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, errNotFound
	}
	if err != nil {
		return Session{}, fmt.Errorf("find session: %w", err)
	}
	if len(csrfHash) != sha256.Size {
		return Session{}, errors.New("session has an invalid CSRF hash")
	}
	copy(session.csrfHash[:], csrfHash)
	return session, nil
}

func (manager *SessionManager) IsActive(ctx context.Context, userID, sessionID string) (bool, error) {
	if manager.pool == nil {
		manager.mu.RLock()
		defer manager.mu.RUnlock()
		for _, record := range manager.sessions {
			if record.UserID == userID && record.ID == sessionID && record.ExpiresAt.After(time.Now()) {
				return true, nil
			}
		}
		return false, nil
	}
	var active bool
	if err := manager.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM device_sessions
		WHERE user_id = $1 AND id::text = $2 AND revoked_at IS NULL AND expires_at > now()
	)`, userID, sessionID).Scan(&active); err != nil {
		return false, fmt.Errorf("check session: %w", err)
	}
	return active, nil
}

func (manager *SessionManager) List(ctx context.Context, userID, currentID string) ([]Session, error) {
	if manager.pool == nil {
		manager.mu.RLock()
		defer manager.mu.RUnlock()
		result := make([]Session, 0)
		for _, record := range manager.sessions {
			if record.UserID == userID && record.ExpiresAt.After(time.Now()) {
				session := record
				session.Current = session.ID == currentID
				result = append(result, session)
			}
		}
		return result, nil
	}
	rows, err := manager.pool.Query(ctx, `SELECT id::text, user_id::text, device_name, expires_at, created_at
		FROM device_sessions WHERE user_id = $1 AND revoked_at IS NULL AND expires_at > now()
		ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	defer rows.Close()
	result := make([]Session, 0)
	for rows.Next() {
		var session Session
		if err := rows.Scan(&session.ID, &session.UserID, &session.DeviceName, &session.ExpiresAt, &session.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan session: %w", err)
		}
		session.Current = session.ID == currentID
		result = append(result, session)
	}
	return result, rows.Err()
}

func (manager *SessionManager) Revoke(ctx context.Context, userID, sessionID string) error {
	if manager.pool == nil {
		manager.mu.Lock()
		defer manager.mu.Unlock()
		for tokenHash, record := range manager.sessions {
			if record.UserID == userID && record.ID == sessionID {
				delete(manager.sessions, tokenHash)
				return nil
			}
		}
		return errNotFound
	}
	transaction, err := manager.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("start session revocation: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	var revokedID string
	err = transaction.QueryRow(ctx, `UPDATE device_sessions SET revoked_at = now()
		WHERE user_id = $1 AND id::text = $2 AND revoked_at IS NULL RETURNING id::text`, userID, sessionID).Scan(&revokedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return errNotFound
	}
	if err != nil {
		return fmt.Errorf("revoke session: %w", err)
	}
	if _, err := transaction.Exec(ctx, `DELETE FROM push_subscriptions WHERE device_session_id = $1`, revokedID); err != nil {
		return fmt.Errorf("remove revoked push subscription: %w", err)
	}
	if err := transaction.Commit(ctx); err != nil {
		return fmt.Errorf("commit session revocation: %w", err)
	}
	return nil
}

func randomToken() (string, error) {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return "", fmt.Errorf("create secure token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}
