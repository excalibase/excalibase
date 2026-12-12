package sshbastion

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// Outcomes and reasons the bastion reports; the control plane takes only
// these outcomes from it.
const (
	outcomeAuthFailed = "auth_failed"
	outcomeKeyChurn   = "key_churn"
	reasonNoLogin     = "no_login"
	reasonChurn       = "churn"

	defaultMaxPendingEvents = 4096
)

// eventKey is what one event counts: an outcome from one address (and, for a
// churn suspension, one key) in one minute.
type eventKey struct {
	minute      time.Time
	outcome     string
	reason      string
	keyID       string
	fingerprint string
	clientIP    string
}

// eventTally folds events per minute until they are sent. It never waits and
// is bounded: past its limit a new one is dropped and counted, while an
// entry already held keeps counting.
type eventTally struct {
	mu      sync.Mutex
	limit   int
	counts  map[eventKey]int
	dropped atomic.Int64
}

func newEventTally(limit int) *eventTally {
	return &eventTally{limit: limit, counts: map[eventKey]int{}}
}

func (t *eventTally) add(key eventKey, at time.Time) {
	key.minute = at.UTC().Truncate(time.Minute)
	t.mu.Lock()
	defer t.mu.Unlock()
	_, held := t.counts[key]
	if !held && len(t.counts) >= t.limit {
		t.dropped.Add(1)
		return
	}
	t.counts[key]++
}

// take returns what is held and empties the tally.
func (t *eventTally) take() []EventReport {
	t.mu.Lock()
	counts := t.counts
	t.counts = map[eventKey]int{}
	t.mu.Unlock()
	events := make([]EventReport, 0, len(counts))
	for key, count := range counts {
		events = append(events, EventReport{At: key.minute, Outcome: key.outcome, Reason: key.reason, KeyID: key.keyID,
			Fingerprint: key.fingerprint, ClientIP: key.clientIP, Count: count})
	}
	return events
}

// flushEvents sends what the tally holds, in batches the control plane
// takes. A failed send is counted per event and not retried: bans are a layer
// above the accept limits, which hold without them.
func (s *Server) flushEvents(ctx context.Context) {
	events := s.events.take()
	for start := 0; start < len(events); start += maxReportBatch {
		batch := events[start:min(start+maxReportBatch, len(events))]
		sendCtx, cancel := context.WithTimeout(ctx, reportSendTimeout)
		err := s.eventSink.SendEvents(sendCtx, batch)
		cancel()
		if err != nil {
			s.failedEvents.Add(int64(len(batch)))
		}
	}
}

// runEvents flushes every interval until ctx ends, then once more.
func (s *Server) runEvents(ctx context.Context) {
	ticker := time.NewTicker(s.reports.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			s.flushEvents(ctx)
		case <-ctx.Done():
			s.flushEvents(context.WithoutCancel(ctx))
			return
		}
	}
}
