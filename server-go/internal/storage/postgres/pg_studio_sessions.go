package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/google/uuid"
)

const (
	insertStudioSessionSQL = `INSERT INTO studio_sessions (token_hash, user_id, method, network, agent, created_at) VALUES ($1, $2, $3, $4, $5, $6)`
	// A session opened by the previous binary during a rolling upgrade has no listing row; adopting it
	// here, as the migration's backfill did, gives it a stable random id so it can be seen and ended.
	adoptStudioSessionsSQL = `INSERT INTO studio_sessions (token_hash, user_id, method, created_at) SELECT t.token_hash, t.user_id, COALESCE(NULLIF(t.name, ''), 'session'), COALESCE(t.created_at, now()) FROM access_tokens t WHERE t.user_id = $1 AND t.scopes = 'session' AND (t.expires_at IS NULL OR t.expires_at > $2) AND NOT EXISTS (SELECT 1 FROM studio_sessions s WHERE s.token_hash = t.token_hash) ON CONFLICT (token_hash) DO NOTHING`
	listStudioSessionsSQL  = `SELECT s.id, s.token_hash, s.method, s.network, s.agent, s.created_at, t.last_used, t.expires_at FROM studio_sessions s JOIN access_tokens t ON t.token_hash = s.token_hash WHERE s.user_id = $1 AND t.user_id = $1 AND t.scopes = 'session' AND (t.expires_at IS NULL OR t.expires_at > $2) ORDER BY s.created_at DESC, s.id`
	revokeStudioSessionSQL = `DELETE FROM access_tokens t USING studio_sessions s WHERE s.id = $1 AND s.user_id = $2 AND t.token_hash = s.token_hash AND t.user_id = $2 AND t.scopes = 'session' AND t.token_hash <> $3`
	revokeOtherSessionsSQL = `DELETE FROM access_tokens WHERE user_id = $1 AND scopes = 'session' AND token_hash <> $2`
)

// CreateSessionToken stores the session token and its listing row together; either both exist or neither.
func (s *Store) CreateSessionToken(ctx context.Context, t *domain.AccessToken, origin domain.StudioSessionOrigin) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin session create: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := insertToken(ctx, tx, t); err != nil {
		return err
	}
	createdAt := time.Now().UTC()
	if t.CreatedAt != nil {
		createdAt = t.CreatedAt.UTC()
	}
	if _, err := tx.ExecContext(ctx, insertStudioSessionSQL, t.TokenHash, t.UserID, origin.Method, origin.Network, origin.Agent, createdAt); err != nil {
		return fmt.Errorf("record the session: %w", err)
	}
	return tx.Commit()
}

func (s *Store) ListStudioSessions(ctx context.Context, userID string, now time.Time) ([]domain.StudioSession, error) {
	if _, err := s.db.ExecContext(ctx, adoptStudioSessionsSQL, userID, now.UTC()); err != nil {
		return nil, fmt.Errorf("adopt sessions with no listing row: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, listStudioSessionsSQL, userID, now.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := []domain.StudioSession{}
	for rows.Next() {
		var session domain.StudioSession
		var lastUsed, expiresAt sql.NullTime
		if err := rows.Scan(&session.ID, &session.TokenHash, &session.Method, &session.Network, &session.Agent, &session.CreatedAt, &lastUsed, &expiresAt); err != nil {
			return nil, err
		}
		session.LastUsed = nullTimePtr(lastUsed)
		session.ExpiresAt = nullTimePtr(expiresAt)
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
}

func (s *Store) RevokeStudioSession(ctx context.Context, userID, sessionID, keepHash string) (bool, error) {
	// A malformed id names no session; checked here so the cast never turns it into a 500.
	if _, err := uuid.Parse(sessionID); err != nil {
		return false, nil
	}
	res, err := s.db.ExecContext(ctx, revokeStudioSessionSQL, sessionID, userID, keepHash)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *Store) RevokeOtherStudioSessions(ctx context.Context, userID, keepHash string) (int64, error) {
	res, err := s.db.ExecContext(ctx, revokeOtherSessionsSQL, userID, keepHash)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
