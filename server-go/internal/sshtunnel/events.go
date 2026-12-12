package sshtunnel

import (
	"context"
	"sync"
	"time"
)

// Batch is what one long-poll answers: the sessions to close, the cursor to
// poll with next, and whether the caller must recheck all its tunnels itself
// because it may have missed a closure.
type Batch struct {
	Close  []string
	Cursor string
	Resync bool
}

// closureReader answers, from the database, the closures recorded after a
// cursor and the cursor to poll with next.
type closureReader interface {
	ClosuresAfter(ctx context.Context, after string) (Batch, error)
}

// Events answers the bastion's long-poll from the closures recorded in the
// platform database, so every replica gives the same answer for the same
// cursor and a poll may move between replicas freely. A notification only
// wakes a waiting poll early; without one the poll still looks again every
// interval, so a lost notification delays a closure and never loses it.
type Events struct {
	reader closureReader
	every  time.Duration
	mu     sync.Mutex
	hint   chan struct{}
}

// NewEvents reads closures through reader and, while a poll waits, looks
// again at least every interval.
func NewEvents(reader closureReader, every time.Duration) *Events {
	return &Events{reader: reader, every: every, hint: make(chan struct{})}
}

// Hint wakes every waiting poll to look again.
func (e *Events) Hint() {
	e.mu.Lock()
	defer e.mu.Unlock()
	close(e.hint)
	e.hint = make(chan struct{})
}

func (e *Events) woken() <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.hint
}

// Wait answers at once when there is something after the cursor, otherwise
// looks again on each hint or interval for up to maxWait.
func (e *Events) Wait(ctx context.Context, after string, maxWait time.Duration) (Batch, error) {
	timer := time.NewTimer(maxWait)
	defer timer.Stop()
	ticker := time.NewTicker(e.every)
	defer ticker.Stop()
	for {
		hint := e.woken()
		batch, err := e.reader.ClosuresAfter(ctx, after)
		if err != nil {
			return Batch{}, err
		}
		if batch.Resync || len(batch.Close) > 0 {
			return batch, nil
		}
		// The read covered everything below the new cursor and found nothing, so waiting on from it is the same poll.
		after = batch.Cursor
		select {
		case <-hint:
		case <-ticker.C:
		case <-timer.C:
			return batch, nil
		case <-ctx.Done():
			return batch, nil
		}
	}
}
