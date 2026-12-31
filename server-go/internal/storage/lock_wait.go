package storage

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"time"
)

// AcquireWait takes lock, waiting for another holder (on any replica) to let
// go. It polls the lock's non-blocking Acquire every `every` until ctx ends, so
// a wait never parks a connection and the caller sets how long it may last. A
// busy lock pool is waited out like a held key; any other failure is returned
// at once, as the end of ctx when ctx has ended (EXC-1511).
func AcquireWait(ctx context.Context, lock LeaderLock, every time.Duration) (LeaderLease, error) {
	for {
		lease, got, err := lock.Acquire(ctx)
		if err == nil && got {
			return lease, nil
		}
		if err != nil && !errors.Is(err, ErrPoolBusy) {
			// A question cut by the end of the wait fails as a dropped
			// connection; to the caller that is still the time running out.
			if ctx.Err() != nil {
				return nil, fmt.Errorf("wait for lock: %w (%v)", ctx.Err(), err)
			}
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

// releaseTimeout bounds giving a lock back, so a database that has stopped
// answering cannot hold the caller (and its other locks) forever.
var releaseTimeout = 10 * time.Second

// HoldWait waits up to wait for lock (polling as AcquireWait does) and returns
// what gives it back. The release has a deadline of its own and is logged when
// it fails: the session is then dropped, which frees the lock either way.
func HoldWait(ctx context.Context, lock LeaderLock, wait, every time.Duration) (func(), error) {
	waitCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	lease, err := AcquireWait(waitCtx, lock, every)
	if err != nil {
		return nil, err
	}
	return func() {
		releaseCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
		defer stop()
		if err := lease.Release(releaseCtx); err != nil {
			log.Printf("ERROR: release lock: %v", err)
		}
	}, nil
}
