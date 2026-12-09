package auth

import (
	"context"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ServiceAccountLastUsedRecorder is implemented by key lookups that can persist when a key last authenticated.
type ServiceAccountLastUsedRecorder interface {
	TouchServiceAccountKeyLastUsed(ctx context.Context, keyID string, at time.Time) error
}

var (
	writingLastUsed      sync.Map
	pendingLastUsedWrite sync.WaitGroup
)

// recordServiceAccountKeyUse persists last_used for a key that just verified, at most once per throttle
// window and never on the request path: the write runs on its own goroutine with its own short deadline, and
// requests that arrive while one is running for the same key start none. Best effort: a failed write is lost.
func recordServiceAccountKeyUse(ctx context.Context, lookup ServiceAccountKeyLookup, key *domain.ServiceAccountKey, now time.Time) {
	recorder, ok := lookup.(ServiceAccountLastUsedRecorder)
	if !ok || (key.LastUsed != nil && now.Sub(*key.LastUsed) < lastUsedThrottle) {
		return
	}
	if _, running := writingLastUsed.LoadOrStore(key.KeyID, struct{}{}); running {
		return
	}
	writeCtx := context.WithoutCancel(ctx)
	pendingLastUsedWrite.Go(func() {
		defer writingLastUsed.Delete(key.KeyID)
		touchCtx, cancel := context.WithTimeout(writeCtx, lastUsedTimeout)
		defer cancel()
		_ = recorder.TouchServiceAccountKeyLastUsed(touchCtx, key.KeyID, now)
	})
}

// waitForLastUsedWrites returns when every write started so far has finished.
func waitForLastUsedWrites() { pendingLastUsedWrite.Wait() }
