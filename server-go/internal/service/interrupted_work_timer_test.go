package service

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// The clock of the pass: nothing before the first 30 seconds, then the work is finished with nobody asking.
func TestTheTimerFinishesInterruptedWork(t *testing.T) {
	l := newCutLab(t, domain.StatusPausing)
	synctest.Test(t, func(t *testing.T) {
		s := l.server(&dyingServer{})
		stop := NewInterruptedWork(l.files, s, s, nil).Start(context.Background())
		time.Sleep(interruptedLookEvery - time.Second)
		synctest.Wait()
		if got := l.row(t).Status; got != string(domain.StatusPausing) {
			t.Fatal("too early:", got)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := l.row(t).Status; got != string(domain.StatusPaused) {
			t.Fatal("nobody finished it:", got)
		}
		stop()
		synctest.Wait()
	})
}
