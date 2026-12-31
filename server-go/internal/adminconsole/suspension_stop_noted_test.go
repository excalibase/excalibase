package adminconsole

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

type stopNotes struct {
	SuspensionStore
	landed *atomic.Int32
}

func (s stopNotes) NoteStop(ctx context.Context, userID string) error {
	s.landed.Add(1)
	return s.SuspensionStore.NoteStop(ctx, userID)
}

// Every stop is noted once it has landed, also a quick one: a release may have come while it was on its way.
func TestEveryStopIsNotedOnceItHasLanded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, _ := w.boot()
		var noted atomic.Int32
		svc.store = stopNotes{svc.store, &noted}
		suspendU1(svc)
		synctest.Wait()
		if noted.Load() == 0 {
			t.Error("a suspension's stops landed and none was noted")
		}
	})
}
