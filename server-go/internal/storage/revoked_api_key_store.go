package storage

import (
	"context"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// RevokedAPIKeyStore keeps the revoked list every copy reads (EXC-1221).
type RevokedAPIKeyStore interface {
	RecordRevokedAPIKey(ctx context.Context, row domain.RevokedAPIKey) (bool, error)
	RemoveRevokedAPIKey(ctx context.Context, row domain.RevokedAPIKey) error
	RevokedAPIKeys(ctx context.Context, since time.Time) ([]domain.RevokedAPIKey, error)
	// RecordEndedSessions lists app sign-ins as over until expiresAt, all or none (EXC-1325).
	RecordEndedSessions(ctx context.Context, projectID string, sessionIDs []string, expiresAt, now time.Time) error
	// EndedSessions lists the sign-ins whose rows have not expired at now.
	EndedSessions(ctx context.Context, now time.Time) ([]domain.EndedSession, error)
	// StampRevokedAPIKey refuses a key's tokens to a time without moving the time of its revoke (EXC-1292).
	StampRevokedAPIKey(ctx context.Context, row domain.RevokedAPIKey, refusedTo time.Time) error
	// APIKeyRevocations is every revoke on record for a project and the highest key number seen there (EXC-1292).
	APIKeyRevocations(ctx context.Context, projectID string) ([]domain.RevokedAPIKey, int64, error)
}
