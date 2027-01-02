package service

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// An organisation's delete that hangs has a turn of its own: it keeps no pause or project delete waiting.
func TestAHangingOrgDeleteKeepsNoPauseWaiting(t *testing.T) {
	l := newCutLab(t, domain.StatusPausing)
	synctest.Test(t, func(t *testing.T) {
		s := l.server(&dyingServer{})
		var asked atomic.Int32
		w := NewInterruptedWork(l.files, s, s, nil)
		w.SetOrgDeletes(func(ctx context.Context) {
			asked.Add(1)
			<-ctx.Done()
		})
		stop := w.Start(context.Background())
		time.Sleep(3*interruptedLookEvery + time.Second)
		synctest.Wait()
		if got := l.row(t).Status; got != string(domain.StatusPaused) || asked.Load() != 1 {
			t.Errorf("reads %s, the delete was started %d times", got, asked.Load())
		}
		stop()
		synctest.Wait()
	})
}
