package sshtunnel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"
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

// Events hands closures to the bastion's long-poll. It keeps the last few
// closures in memory under a cursor of this replica's epoch and a counter. A
// poll that names another epoch (the bastion reached another replica, or this
// one restarted), or one older than the ring holds, is told to resync, which
// the bastion answers with a plain recheck of all its tunnels: a missed push
// is never a missed closure, only a slower one.
type Events struct {
	mu      sync.Mutex
	epoch   string
	seq     uint64
	oldest  uint64
	ring    []closure
	size    int
	changed chan struct{}
}

// NewEvents keeps the last size closures.
func NewEvents(size int) *Events {
	raw := make([]byte, 6)
	_, _ = rand.Read(raw)
	return &Events{epoch: hex.EncodeToString(raw), size: max(size, 1), changed: make(chan struct{})}
}

// Publish records that these sessions were closed and wakes every waiting poll.
func (e *Events) Publish(ids []string) {
	if len(ids) == 0 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seq++
	e.ring = append(e.ring, closure{seq: e.seq, ids: slices.Clone(ids)})
	if len(e.ring) > e.size {
		e.ring = e.ring[len(e.ring)-e.size:]
	}
	e.oldest = e.ring[0].seq
	e.wake()
}

// Resync tells every poll, waiting or to come, to recheck all its tunnels.
func (e *Events) Resync() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seq++
	e.ring, e.oldest = nil, e.seq+1
	e.wake()
}

// wake releases the waiters. The caller holds the lock.
func (e *Events) wake() {
	close(e.changed)
	e.changed = make(chan struct{})
}

func (e *Events) cursor() string { return fmt.Sprintf("%s.%d", e.epoch, e.seq) }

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
// The caller holds the lock.
func (e *Events) since(after string) (Batch, bool) {
	seen, ok := e.parse(after)
	if !ok || seen > e.seq || seen+1 < e.oldest {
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

func (e *Events) parse(cursor string) (uint64, bool) {
	epoch, number, found := strings.Cut(cursor, ".")
	if !found || epoch != e.epoch {
		return 0, false
	}
	seq, err := strconv.ParseUint(number, 10, 64)
	return seq, err == nil
}
