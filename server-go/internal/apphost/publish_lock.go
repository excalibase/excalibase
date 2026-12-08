package apphost

import (
	"context"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	publishLockPrefix = "app-publish:"
	publishLockPoll   = 250 * time.Millisecond
	// publishLockWait outlasts any other publish of the project; the build's own deadline is usually shorter.
	publishLockWait = time.Hour
)

// PublishLock serializes a project's image publishes across replicas
// (EXC-540): the quota is measured, the image pushed and its room made under
// one lock. Its connection comes from a lock pool: held on the query pool, as
// many publishes as that pool has connections waited for each other's queries
// forever (EXC-916).
type PublishLock struct {
	lock func(key int64) storage.LeaderLock
}

func NewPublishLock(lock func(key int64) storage.LeaderLock) *PublishLock {
	return &PublishLock{lock: lock}
}

// Lock waits for the project's lock; the returned function releases it.
func (l *PublishLock) Lock(ctx context.Context, projectID string) (func(), error) {
	unlock, err := storage.HoldWait(ctx, l.lock(storage.LockKey(publishLockPrefix, projectID)), publishLockWait, publishLockPoll)
	if err != nil {
		return nil, fmt.Errorf("take the publish lock: %w", err)
	}
	return unlock, nil
}
