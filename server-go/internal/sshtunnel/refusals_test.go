package sshtunnel

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

// stuckStore never finishes recording events, as when the event lock is held
// by every other replica.
type stuckStore struct {
	*memStore
	release chan struct{}
}

func (s stuckStore) RecordAuthEvents(context.Context, []AuthEvent, int) (int, error) {
	<-s.release
	return 0, nil
}

// A refusal is answered without waiting on the database: a flood of refusals
// must never hold connections or queue on the event lock.
func TestOpen_ARefusalIsAnsweredWithoutWaitingOnTheStore(t *testing.T) {
	d := newDecider()
	store := stuckStore{memStore: newMemStore(), release: make(chan struct{})}
	defer close(store.release)
	svc, err := NewService(d, d, ratelimit.NewMemory(), store, newGuard(t, newMemEdgeStore()), roomy())
	if err != nil {
		t.Fatal(err)
	}
	d.refuseFrom(keyX, projectP, domain.SSHDenyForbidden)
	answered := make(chan Opened, 1)
	go func() { answered <- svc.Open(context.Background(), openReq(keyX, projectP)) }()
	select {
	case got := <-answered:
		if got.Allow || got.Reason != domain.SSHDenyForbidden {
			t.Fatalf("got %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the refusal waited on the store")
	}
}

// Refusals are counted in memory and written as one row per minute, reason,
// key, user and address when flushed.
func TestFlushRefusals_WritesOneCountedRowPerRefusalKind(t *testing.T) {
	r := newRig(t, roomy())
	r.decider.refuseFrom(keyX, projectP, domain.SSHDenyForbidden)
	for range 3 {
		r.open(keyX, projectP)
	}
	if len(r.store.eventList()) != 0 {
		t.Fatal("a refusal was written in the call")
	}
	if err := r.svc.FlushRefusals(context.Background()); err != nil {
		t.Fatal(err)
	}
	events := r.store.eventList()
	if len(events) != 1 || events[0].Count != 3 || events[0].KeyID != keyX || events[0].UserID != userX ||
		events[0].Reason != string(domain.SSHDenyForbidden) || events[0].ClientIP != clientAddr {
		t.Fatalf("events %+v", events)
	}
	if err := r.svc.FlushRefusals(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.store.eventList()) != 1 {
		t.Fatalf("a flush wrote the same refusals twice: %+v", r.store.eventList())
	}
}

// Past the per-minute cap of distinct rows, a refusal is still counted, under
// its minute and reason alone, so memory stays bounded however many keys or
// addresses a flood uses.
func TestFlushRefusals_KindsPastTheCapAreFoldedAndStillCounted(t *testing.T) {
	cfg := roomy()
	cfg.AuthEventsPerMinute = 2
	r := newRig(t, cfg)
	for _, key := range []string{keyX, keyX2, keyY} {
		r.decider.refuseFrom(key, projectP, domain.SSHDenySwitchOff)
		r.open(key, projectP)
	}
	if err := r.svc.FlushRefusals(context.Background()); err != nil {
		t.Fatal(err)
	}
	events := r.store.eventList()
	total, folded := 0, 0
	for _, event := range events {
		total += event.Count
		if event.KeyID == "" && event.ClientIP == "" && event.UserID == "" && event.Reason == string(domain.SSHDenySwitchOff) {
			folded++
		}
	}
	if len(events) != 3 || total != 3 || folded != 1 {
		t.Fatalf("events %+v", events)
	}
}

// The flush loop writes what is left when it is stopped.
func TestRunRefusalFlush_FlushesOnStop(t *testing.T) {
	r := newRig(t, roomy())
	r.decider.refuseFrom(keyX, projectP, domain.SSHDenyForbidden)
	r.open(keyX, projectP)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		r.svc.RunRefusalFlush(ctx, time.Hour)
		close(done)
	}()
	cancel()
	<-done
	if events := r.store.eventList(); len(events) != 1 || events[0].Count != 1 {
		t.Fatalf("events %+v", events)
	}
}

// take lists the folded rows first, in a fixed order, so a flush the cap cuts
// short drops a single kind's row before the fold that counts a whole flood.
func TestRefusalTally_TakeListsFoldedRowsFirst(t *testing.T) {
	minute := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	for range 5 {
		tally := newRefusalTally(20)
		for i := range 30 {
			// The fold is of a later minute, so only the fold-first rule puts it ahead.
			at := minute
			if i >= 20 {
				at = minute.Add(time.Minute)
			}
			tally.add(refusalKind{at: at, reason: string(domain.SSHDenyForbidden), keyID: fmt.Sprintf("key-%02d", i), clientIP: clientAddr})
		}
		events := tally.take()
		if len(events) != 21 || events[0].KeyID != "" || events[0].ClientIP != "" || events[0].Count != 10 {
			t.Fatalf("first event %+v of %d", events[0], len(events))
		}
		for i := 2; i < len(events); i++ {
			if events[i-1].KeyID >= events[i].KeyID {
				t.Fatalf("order is not fixed at %d: %q before %q", i, events[i-1].KeyID, events[i].KeyID)
			}
		}
	}
}
