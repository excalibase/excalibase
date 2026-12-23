// Package workqueue holds the parts a leased database queue needs whatever the
// queued work is: concurrency slots, retry backoff, unguessable ids, the leader
// seam for time-based firing and the schedule rules. The function scheduler and
// workflows both build on it.
package workqueue

import "context"

// Semaphore bounds how many invocations are in flight. A tenant can write
// millions of due rows; without a bound the sweep would answer that with
// millions of goroutines and runtime calls.
type Semaphore struct {
	slots chan struct{}
}

// NewSemaphore returns a semaphore of n slots. n <= 0 yields a single slot:
// a limiter that allows nothing would stop its queue entirely.
func NewSemaphore(n int) *Semaphore {
	if n <= 0 {
		n = 1
	}
	return &Semaphore{slots: make(chan struct{}, n)}
}

// Acquire blocks until a slot is free or the context ends.
func (s *Semaphore) Acquire(ctx context.Context) error {
	select {
	case s.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Release returns a slot. Calling it without a matching Acquire is a
// programming error: it panics rather than blocking on an empty channel,
// because a blocked release is a goroutine that never reports the bug.
func (s *Semaphore) Release() {
	select {
	case <-s.slots:
	default:
		panic("workqueue: Semaphore.Release without a matching Acquire")
	}
}

// InUse is how many slots are taken right now.
func (s *Semaphore) InUse() int { return len(s.slots) }
