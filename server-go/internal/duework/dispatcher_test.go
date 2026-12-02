package duework

import (
	"context"
	"errors"
	"io"
	"log"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

var clock = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

type handlerFunc func(context.Context, storage.DueWork) Outcome

func (h handlerFunc) Handle(ctx context.Context, w storage.DueWork) Outcome { return h(ctx, w) }

func newDispatcher(store storage.DueWorkStore, handlers map[string]Handler) *Dispatcher {
	return New(Config{
		Store: store, Owner: "replica-a", Handlers: handlers,
		Lease: time.Minute, Heartbeat: 10 * time.Millisecond, Limit: 10, Concurrency: 4,
		Now: func() time.Time { return clock }, Logger: log.New(io.Discard, "", 0),
	})
}

func row(kind, project string, attempts int) storage.DueWork {
	return storage.DueWork{Kind: kind, ProjectID: project, DueAt: clock, Attempts: attempts}
}

func TestASuccessfulRunRearmsTheRowAtTheHandlersNextTime(t *testing.T) {
	next := clock.Add(7 * time.Minute)
	store := newFakeStore(row("k", "p", 1))
	d := newDispatcher(store, map[string]Handler{"k": handlerFunc(func(context.Context, storage.DueWork) Outcome { return Outcome{Next: next} })})
	d.Tick(context.Background())
	done, failed, _, _ := store.snapshot()
	if len(done) != 1 || !done[0].at.Equal(next) || len(failed) != 0 {
		t.Fatalf("completed=%+v failed=%+v, want one completion at %v", done, failed, next)
	}
}

func TestAFailureBacksOffAndTheBackoffIsCapped(t *testing.T) {
	for _, tc := range []struct {
		attempts int
		want     time.Duration
	}{{1, 5 * time.Second}, {2, 10 * time.Second}, {3, 20 * time.Second}, {40, 5 * time.Minute}} {
		store := newFakeStore(row("k", "p", tc.attempts))
		d := newDispatcher(store, map[string]Handler{"k": handlerFunc(func(context.Context, storage.DueWork) Outcome { return Outcome{Err: errors.New("down")} })})
		d.Tick(context.Background())
		_, failed, _, _ := store.snapshot()
		if len(failed) != 1 || failed[0].at.Sub(clock) != tc.want || failed[0].err != "down" {
			t.Fatalf("attempt %d: failed=%+v, want retry in %v with the error", tc.attempts, failed, tc.want)
		}
	}
}

func TestAPanickingHandlerCountsAsAFailureAndTheNextRowStillRuns(t *testing.T) {
	store := newFakeStore(row("k", "boom", 1), row("k", "fine", 1))
	d := newDispatcher(store, map[string]Handler{"k": handlerFunc(func(_ context.Context, w storage.DueWork) Outcome {
		if w.ProjectID == "boom" {
			panic("tenant data")
		}
		return Outcome{Next: clock.Add(time.Minute)}
	})})
	d.Tick(context.Background())
	done, failed, _, _ := store.snapshot()
	if len(failed) != 1 || failed[0].project != "boom" || len(done) != 1 || done[0].project != "fine" {
		t.Fatalf("completed=%+v failed=%+v", done, failed)
	}
}

func TestDeleteAndReleaseOutcomesAreHonoured(t *testing.T) {
	store := newFakeStore(row("k", "gone", 1), row("k", "later", 1))
	d := newDispatcher(store, map[string]Handler{"k": handlerFunc(func(_ context.Context, w storage.DueWork) Outcome {
		if w.ProjectID == "gone" {
			return Outcome{Delete: true}
		}
		return Outcome{Release: true}
	})})
	d.Tick(context.Background())
	done, failed, released, deleted := store.snapshot()
	if len(deleted) != 1 || deleted[0].project != "gone" || len(released) != 1 || released[0].project != "later" || len(done)+len(failed) != 0 {
		t.Fatalf("done=%+v failed=%+v released=%+v deleted=%+v", done, failed, released, deleted)
	}
}

func TestARowOfAnUnknownKindFailsInsteadOfStayingLeased(t *testing.T) {
	store := newFakeStore(row("mystery", "p", 1))
	newDispatcher(store, map[string]Handler{}).Tick(context.Background())
	if _, failed, _, _ := store.snapshot(); len(failed) != 1 {
		t.Fatalf("failed=%+v, want the unknown kind recorded as a failure", failed)
	}
}

func TestALongRunKeepsItsLeaseAndALostLeaseCancelsTheHandler(t *testing.T) {
	store := newFakeStore(row("k", "p", 1))
	var cancelled atomic.Bool
	d := newDispatcher(store, map[string]Handler{"k": handlerFunc(func(ctx context.Context, _ storage.DueWork) Outcome {
		time.Sleep(60 * time.Millisecond)
		store.mu.Lock()
		store.extendOK = false
		store.mu.Unlock()
		select {
		case <-ctx.Done():
			cancelled.Store(true)
		case <-time.After(2 * time.Second):
		}
		return Outcome{Next: clock}
	})})
	d.Tick(context.Background())
	store.mu.Lock()
	extends := store.extends
	store.mu.Unlock()
	if extends < 2 {
		t.Fatalf("lease extended %d times during a long run", extends)
	}
	if !cancelled.Load() {
		t.Fatal("a handler that lost its lease kept running")
	}
	if done, _, _, _ := store.snapshot(); len(done) != 0 {
		t.Fatalf("a replica that lost the lease still completed the row: %+v", done)
	}
}

func TestRunClaimsOnATickerAndStopsWhenCancelled(t *testing.T) {
	store := newFakeStore(row("k", "p", 1))
	ran := make(chan struct{}, 1)
	d := newDispatcher(store, map[string]Handler{"k": handlerFunc(func(context.Context, storage.DueWork) Outcome {
		ran <- struct{}{}
		return Outcome{Next: clock}
	})})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { d.Run(ctx, 5*time.Millisecond); close(stopped) }()
	select {
	case <-ran:
	case <-time.After(2 * time.Second):
		t.Fatal("the dispatcher never ran the claimed row")
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}
