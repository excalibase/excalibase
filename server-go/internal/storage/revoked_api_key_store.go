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
	// APIKeyRevocations is every revoke on record for a project and the highest key number seen there (EXC-1292).
	APIKeyRevocations(ctx context.Context, projectID string) ([]domain.RevokedAPIKey, int64, error)
}
