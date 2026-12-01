package service

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// stampMemory is how long a handed-out stamp is remembered. Two backups named
// for the same second can only meet while the clock is still in that second,
// so a minute is far more than the names need.
const stampMemory = time.Minute

// backupStamps hands out the second a manual backup is named for. Backups are
// named for their start to the second, so two started in the same second
// would share a name and the second would overwrite the first (EXC-516). A
// stamp is therefore never given twice for one project: a repeat moves on to
// the next second that is free.
type backupStamps struct {
	mu     sync.Mutex
	issued map[string][]time.Time
}

func (b *backupStamps) next(projectID string, now time.Time) time.Time {
	stamp := now.UTC().Truncate(time.Second)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.issued == nil {
		b.issued = map[string][]time.Time{}
	}
	recent := slices.DeleteFunc(b.issued[projectID], func(at time.Time) bool { return stamp.Sub(at) > stampMemory })
	for slices.ContainsFunc(recent, stamp.Equal) {
		stamp = stamp.Add(time.Second)
	}
	b.issued[projectID] = append(recent, stamp)
	return stamp
}

const (
	backupNameLockPrefix = "backup-name:"
	backupNameLockWait   = 30 * time.Second
	backupNameLockPoll   = 50 * time.Millisecond
)

// claim names a manual backup for the first second that neither this process
// nor the cluster has used for the project, and runs create with it while the
// project's name lock is held, so another replica's claim sees what create made
// (EXC-914). The stamps above only know one process; taken asks the cluster.
// With no nameLock only this process is guarded, as on one replica.
func (b *backupStamps) claim(ctx context.Context, nameLock func(int64) storage.LeaderLock, projectID string, now time.Time,
	taken func(time.Time) (bool, error), create func(time.Time) error) (time.Time, error) {
	if nameLock != nil {
		release, err := storage.HoldWait(ctx, nameLock(storage.LockKey(backupNameLockPrefix, projectID)), backupNameLockWait, backupNameLockPoll)
		if err != nil {
			return time.Time{}, err
		}
		defer release()
	}
	for {
		stamp := b.next(projectID, now)
		used, err := taken(stamp)
		if err != nil {
			return time.Time{}, err
		}
		if !used {
			return stamp, create(stamp)
		}
		now = stamp.Add(time.Second)
	}
}
