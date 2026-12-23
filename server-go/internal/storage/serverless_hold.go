package storage

import (
	"context"
	"time"
)

// ServerlessHoldStore keeps the operations that hold a serverless database
// awake (EXC-1164). A hold lapses by the database's clock unless put again.
type ServerlessHoldStore interface {
	// PutServerlessHold records or renews owner's hold for ttl.
	PutServerlessHold(ctx context.Context, projectID, owner string, ttl time.Duration) error
	// DeleteServerlessHold ends owner's hold; none is not an error.
	DeleteServerlessHold(ctx context.Context, projectID, owner string) error
	// ServerlessHeld reports whether any hold on the project is live.
	ServerlessHeld(ctx context.Context, projectID string) (bool, error)
}
