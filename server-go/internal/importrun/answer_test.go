package importrun

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/tableimport"
)

// Until the caller has its 202, hanging up stops the import as it always did: a retry would double the rows.
func TestARequestDroppedBeforeItsAnswerStopsTheImport(t *testing.T) {
	for name, async := range map[string]bool{"waiting": false, "async": true} {
		t.Run(name, func(t *testing.T) {
			store := NewMemoryStore()
			r := newRunner(store, &fakeProbe{status: txAborted})
			r.syncWait = time.Hour
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			h := start(t, r, func(runCtx context.Context, _ tableimport.Hooks) (tableimport.Result, error) {
				select {
				case <-runCtx.Done():
					return tableimport.Result{}, runCtx.Err()
				case <-time.After(5 * time.Second):
					return tableimport.Result{Rows: 1}, nil
				}
			})
			run, err, done := h.Await(ctx, async)
			if !done || err == nil || run.Status != Failed {
				t.Fatalf("got %+v %v %v", run, err, done)
			}
			if got := stored(t, store, run.ID); got.Status != Failed || got.Error != droppedUnsaved || got.Accepted {
				t.Fatalf("stored %+v", got)
			}
		})
	}
}

func TestOnlyARunAnswered202IsMarkedAccepted(t *testing.T) {
	store := NewMemoryStore()
	r := newRunner(store, &fakeProbe{})
	gate := make(chan struct{})
	slow := start(t, r, func(context.Context, tableimport.Hooks) (tableimport.Result, error) {
		<-gate
		return tableimport.Result{Rows: 1}, nil
	})
	run, _, done := slow.Await(context.Background(), false)
	if done || !run.Accepted || !stored(t, store, run.ID).Accepted {
		t.Fatalf("answered 202: %+v, stored %+v", run, stored(t, store, run.ID))
	}
	close(gate)
	r.Wait(context.Background())
	if got := stored(t, store, run.ID); got.Status != Completed || !got.Accepted {
		t.Fatalf("after it ended: %+v", got)
	}

	r.syncWait = time.Hour
	quick := start(t, r, func(context.Context, tableimport.Hooks) (tableimport.Result, error) {
		return tableimport.Result{Rows: 1}, nil
	})
	run, _, done = quick.Await(context.Background(), false)
	if !done || run.Accepted || stored(t, store, run.ID).Accepted {
		t.Fatalf("answered at once: %+v", run)
	}
}

// A run this copy holds is not orphaned, however long its heartbeat has been silent.
func TestTheReaperSparesARunThisCopyHolds(t *testing.T) {
	store := NewMemoryStore()
	r := newRunner(store, &fakeProbe{status: txAborted})
	r.heartbeatEvery = time.Hour
	gate := make(chan struct{})
	h := start(t, r, func(context.Context, tableimport.Hooks) (tableimport.Result, error) {
		<-gate
		return tableimport.Result{Rows: 1}, nil
	})
	id := h.first.ID
	if _, err := store.Heartbeat(context.Background(), project, id, time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	settled, err := r.ReapOnce(context.Background())
	if err != nil || settled != 0 || stored(t, store, id).Status != Running {
		t.Fatalf("settled %d %v: %+v", settled, err, stored(t, store, id))
	}
	close(gate)
	r.Wait(context.Background())
}
