package storage

import (
	"context"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// StudioSessionStore lists and ends an account's own Studio browser sessions (EXC-990). Every call is
// scoped to the account inside its statement, so another account's session id matches nothing.
type StudioSessionStore interface {
	// ListStudioSessions returns the account's live session-scope tokens, newest first.
	ListStudioSessions(ctx context.Context, userID string, now time.Time) ([]domain.StudioSession, error)
	// RevokeStudioSession ends one of the account's sessions by its public id, never the one whose token
	// hash is keepHash; false when no such session of the account exists.
	RevokeStudioSession(ctx context.Context, userID, sessionID, keepHash string) (bool, error)
	// RevokeOtherStudioSessions ends every session of the account but keepHash and answers how many ended.
	RevokeOtherStudioSessions(ctx context.Context, userID, keepHash string) (int64, error)
}
