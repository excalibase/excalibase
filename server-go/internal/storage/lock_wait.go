package storage

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"time"
)

// AcquireWait takes lock, waiting for another holder (on any replica) to let
// go. It polls the lock's non-blocking Acquire every `every` until ctx ends, so
// a wait never parks a connection and the caller sets how long it may last. A
// busy lock pool is waited out like a held key; any other failure is returned
// at once.
func AcquireWait(ctx context.Context, lock LeaderLock, every time.Duration) (LeaderLease, error) {
	for {
		lease, got, err := lock.Acquire(ctx)
		if err == nil && got {
			return lease, nil
		}
		if err != nil && !errors.Is(err, ErrPoolBusy) {
			return nil, err
		}
		timer := time.NewTimer(every)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("wait for lock: %w", ctx.Err())
		case <-timer.C:
		}
	}
}

// LockKey maps a name and an id onto the advisory-lock key space. Every replica
// must compute the same key for the same pair, so the prefix is a wire format:
// changing one leaves a rolling update with two keys for one thing. The high
// bit is cleared so the key is a positive int64.
func LockKey(prefix, id string) int64 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(prefix + id))
	return int64(hash.Sum64() &^ (1 << 63))
}
