package sshtunnel

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"
)

// DefaultRefusalFlushInterval is how often a replica writes the refusals it
// counted.
const DefaultRefusalFlushInterval = 5 * time.Second

// finalFlushTimeout bounds the last write when the flush loop stops.
const finalFlushTimeout = 5 * time.Second

// refusalKind is what one refusal row counts: a minute, a reason, and who and
// from where. A kind with no key, user or address is the reason's fold.
type refusalKind struct {
	at       time.Time
	reason   string
	keyID    string
	userID   string
	clientIP string
}

// refusalTally counts refusals in memory, so answering one never waits on the
// database. Its distinct kinds are capped; past the cap a refusal is counted
// under its minute and reason alone.
type refusalTally struct {
	mu       sync.Mutex
	counts   map[refusalKind]int
	maxKinds int
}

func newRefusalTally(maxKinds int) *refusalTally {
	return &refusalTally{counts: map[refusalKind]int{}, maxKinds: maxKinds}
}

func (t *refusalTally) add(kind refusalKind) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, seen := t.counts[kind]; !seen && len(t.counts) >= t.maxKinds {
		kind = refusalKind{at: kind.at, reason: kind.reason}
	}
	t.counts[kind]++
}

// take empties the tally and returns what it counted as events, folded rows
// first so the cap drops them last, then in a fixed order.
func (t *refusalTally) take() []AuthEvent {
	t.mu.Lock()
	counts := t.counts
	t.counts = map[refusalKind]int{}
	t.mu.Unlock()
	events := make([]AuthEvent, 0, len(counts))
	for kind, count := range counts {
		events = append(events, AuthEvent{At: kind.at, Outcome: OutcomeOpenRefused, Reason: kind.reason,
			KeyID: kind.keyID, UserID: kind.userID, ClientIP: kind.clientIP, Count: count})
	}
	slices.SortFunc(events, compareRefusalRows)
	return events
}

func compareRefusalRows(a, b AuthEvent) int {
	return cmp.Or(
		cmp.Compare(foldRank(a), foldRank(b)),
		a.At.Compare(b.At),
		cmp.Compare(a.Reason, b.Reason),
		cmp.Compare(a.KeyID, b.KeyID),
		cmp.Compare(a.UserID, b.UserID),
		cmp.Compare(a.ClientIP, b.ClientIP),
	)
}

// foldRank is 0 for a fold, which carries no key, user or address.
func foldRank(event AuthEvent) int {
	if event.KeyID == "" && event.UserID == "" && event.ClientIP == "" {
		return 0
	}
	return 1
}

// FlushRefusals writes the refusals counted since the last flush, under the
// per-minute cap. What a failed write held is lost, and said so in the error.
func (s *Service) FlushRefusals(ctx context.Context) error {
	events := s.refusals.take()
	if len(events) == 0 {
		return nil
	}
	if _, err := s.store.RecordAuthEvents(ctx, events, s.cfg.AuthEventsPerMinute); err != nil {
		return fmt.Errorf("ssh refusals: %d rows not recorded: %w", len(events), err)
	}
	return nil
}

// RunRefusalFlush writes the counted refusals every interval until ctx ends,
// and once more then.
func (s *Service) RunRefusalFlush(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			s.finalFlush(ctx)
			return
		case <-ticker.C:
			s.logFlush(ctx)
		}
	}
}

func (s *Service) finalFlush(ctx context.Context) {
	final, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalFlushTimeout)
	defer cancel()
	s.logFlush(final)
}

func (s *Service) logFlush(ctx context.Context) {
	if err := s.FlushRefusals(ctx); err != nil {
		log.Printf("ERROR: %v", err)
	}
}
