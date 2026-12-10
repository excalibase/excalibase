package sshtunnel

import (
	"context"
	"slices"
	"strconv"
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

type closure struct {
	seq uint64
	ids []string
}

// Events hands closures to the bastion's long-poll. The cursor is the number
// of the last change notification this replica has handled. The number comes
// from a database sequence the trigger draws from, so every replica holds the
// same number for the same change and a poll may move between replicas without
// losing its place. Each replica keeps the last few closures it made under
// those numbers. A poll older than the ring holds, or older than a resync, or
// one with a cursor it cannot read, is told to resync, which the bastion
// answers with a plain recheck of all its tunnels: a missed push is never a
// missed closure, only a slower one.
type Events struct {
	mu      sync.Mutex
	seq     uint64
	floor   uint64
	ring    []closure
	size    int
	changed chan struct{}
}

// NewEvents keeps the last size closures.
func NewEvents(size int) *Events {
	return &Events{size: max(size, 1), changed: make(chan struct{})}
}

// Seq is the number of the last change this replica has handled.
func (e *Events) Seq() uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.seq
}

// Publish records that the change numbered seq closed these sessions and wakes
// every waiting poll. A change that closed nothing still moves the cursor on,
// so a poll that reaches another replica finds it at the same place.
func (e *Events) Publish(seq uint64, ids []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seq = max(e.seq, seq)
	if len(ids) == 0 {
		return
	}
	e.ring = append(e.ring, closure{seq: seq, ids: slices.Clone(ids)})
	if len(e.ring) > e.size {
		e.floor = max(e.floor, e.ring[len(e.ring)-e.size-1].seq)
		e.ring = e.ring[len(e.ring)-e.size:]
	}
	e.wake()
}

// Resync tells every poll, waiting or to come, that holds a cursor before seq
// to recheck all its tunnels. seq must be a number no change has had yet, so
// the cursor a resync hands out is newer than every change it may have missed.
func (e *Events) Resync(seq uint64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seq = max(e.seq, seq)
	e.floor = e.seq
	e.ring = nil
	e.wake()
}

// wake releases the waiters. The caller holds the lock.
func (e *Events) wake() {
	close(e.changed)
	e.changed = make(chan struct{})
}

func (e *Events) cursor() string { return strconv.FormatUint(e.seq, 10) }

// Wait answers at once when there is something after the cursor, otherwise
// holds for up to maxWait.
func (e *Events) Wait(ctx context.Context, after string, maxWait time.Duration) Batch {
	timer := time.NewTimer(maxWait)
	defer timer.Stop()
	for {
		e.mu.Lock()
		batch, ready := e.since(after)
		changed := e.changed
		e.mu.Unlock()
		if ready {
			return batch
		}
		select {
		case <-changed:
		case <-timer.C:
			return batch
		case <-ctx.Done():
			return batch
		}
	}
}

// since is what the cursor has not seen. ready is false when there is nothing.
// A cursor ahead of this replica means another replica heard a change first:
// this one holds the poll until it hears it too. The caller holds the lock.
func (e *Events) since(after string) (Batch, bool) {
	seen, err := strconv.ParseUint(after, 10, 64)
	if err != nil || seen < e.floor {
		return Batch{Cursor: e.cursor(), Resync: true}, true
	}
	var ids []string
	for _, c := range e.ring {
		if c.seq > seen {
			for _, id := range c.ids {
				if !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
			}
		}
	}
	return Batch{Close: ids, Cursor: e.cursor()}, len(ids) > 0
}
