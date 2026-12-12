package fakestore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// sessionScope is auth.ScopeSession; this package cannot import auth, whose tests import it.
const sessionScope = "session"

// The fake keeps no separate listing rows: a session's public id is a hash of its token hash, which is
// enough for routing and wiring tests and never the token hash itself.
func fakeSessionID(tokenHash string) string {
	sum := sha256.Sum256([]byte("session-id:" + tokenHash))
	return hex.EncodeToString(sum[:])
}

func isSession(token *domain.AccessToken, userID string) bool {
	return token.UserID == userID && token.Scopes == sessionScope
}

// CreateSessionToken stores the session token; the listing row is implied by its scope.
func (s *Tokens) CreateSessionToken(ctx context.Context, token *domain.AccessToken, _ domain.StudioSessionOrigin) error {
	return s.CreateToken(ctx, token)
}

func (s *Tokens) ListStudioSessions(_ context.Context, userID string, now time.Time) ([]domain.StudioSession, error) {
	sessions := []domain.StudioSession{}
	for hash, token := range s.ByHash {
		if !isSession(token, userID) || (token.ExpiresAt != nil && !token.ExpiresAt.After(now)) {
			continue
		}
		created := now
		if token.CreatedAt != nil {
			created = *token.CreatedAt
		}
		sessions = append(sessions, domain.StudioSession{ID: fakeSessionID(hash), TokenHash: hash, Method: token.Name, CreatedAt: created, LastUsed: token.LastUsed, ExpiresAt: token.ExpiresAt})
	}
	return sessions, nil
}

func (s *Tokens) RevokeStudioSession(_ context.Context, userID, sessionID, keepHash string) (bool, error) {
	for hash, token := range s.ByHash {
		if isSession(token, userID) && fakeSessionID(hash) == sessionID && hash != keepHash {
			delete(s.ByHash, hash)
			return true, nil
		}
	}
	return false, nil
}

func (s *Tokens) RevokeOtherStudioSessions(_ context.Context, userID, keepHash string) (int64, error) {
	var ended int64
	for hash, token := range s.ByHash {
		if isSession(token, userID) && hash != keepHash {
			delete(s.ByHash, hash)
			ended++
		}
	}
	return ended, nil
}
