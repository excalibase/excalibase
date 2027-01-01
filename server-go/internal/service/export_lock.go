package service

import (
	"context"
	"errors"
	"hash/fnv"
	"log"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ExportLocker keeps one snapshot dump per project across every provisioning
// replica. TryLock reports ok=false when another export holds the key; the
// release func ends the hold.
type ExportLocker interface {
	TryLock(ctx context.Context, key string) (release func(), ok bool, err error)
}

const exportLockPrefix = "snapshot-export:"

// memoryExportLocker holds the keys of one process: right for one replica and
// for tests.
type memoryExportLocker struct {
	mu   sync.Mutex
	held map[string]bool
}

func (l *memoryExportLocker) TryLock(_ context.Context, key string) (func(), bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.held == nil {
		l.held = map[string]bool{}
	}
	if l.held[key] {
		return nil, false, nil
	}
	l.held[key] = true
	return func() {
		l.mu.Lock()
		delete(l.held, key)
		l.mu.Unlock()
	}, true, nil
}

// ErrTooManyExports is an export refused because as many are already running
// as the platform's lock connections allow, or the pool had none free.
var ErrTooManyExports = errors.New("too many snapshot exports are running; try again in a moment")

// leaseExportLocker takes the project's lock from a lock source such as the
// store's lifecycle pool. That pool is separate from the main one: a dump holds
// its lock for minutes, and holding a main-pool connection that long would
// starve the API. A replica that dies drops its session, and the lock with it.
type leaseExportLocker struct {
	lock func(key int64) storage.LeaderLock
}

// NewLeaseExportLocker shares the one-export rule across replicas through lock.
func NewLeaseExportLocker(lock func(key int64) storage.LeaderLock) ExportLocker {
	return &leaseExportLocker{lock: lock}
}

func (l *leaseExportLocker) TryLock(ctx context.Context, project string) (func(), bool, error) {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(exportLockPrefix + project))
	lease, ok, err := storage.AcquireQueued(ctx, l.lock(int64(hash.Sum64())))
	if errors.Is(err, storage.ErrPoolBusy) {
		return nil, false, ErrTooManyExports
	}
	if err != nil || !ok {
		return nil, false, err
	}
	return func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), exportUnlockTimeout)
		defer cancel()
		if err := lease.Release(releaseCtx); err != nil {
			log.Printf("ERROR: snapshot export lock for %s: %v", project, err)
		}
	}, true, nil
}

const exportUnlockTimeout = 10 * time.Second
