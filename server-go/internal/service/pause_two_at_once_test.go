package service

import (
	"context"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestTwoPausesAtTheSameMomentUseTheStoredName(t *testing.T) {
	for i := 0; i < 30; i++ {
		svc, mock, inst := storedNamesPause(t, false, "db-cluster")
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for n := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[n] = svc.Pause(context.Background(), inst.ProjectID, domain.PauseReasonManual)
			}()
		}
		wg.Wait()
		if asleep, note := noteOf(mock, storedCluster); asleep != "on" || note != storedMoment || !nightlyOff(mock, storedNightly) {
			t.Fatalf("round %d: %q %q %v", i, asleep, note, errs)
		}
		if i == 0 {
			t.Logf("answers: %v", errs)
		}
	}
}
