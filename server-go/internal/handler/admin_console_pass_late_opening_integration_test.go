//go:build integration

package handler

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// A release opens something and it takes 3 minutes. Meanwhile the account is suspended again and closed, and its
// row is done. Then the opening lands and that server dies. click: the release is staff's click, which holds no row;
// otherwise it is the lane's, which holds one.
func TestAnOpeningThatLandsAfterANewSuspensionWasFinished(t *testing.T) {
	for _, click := range []bool{false, true} {
		for life := 1; life <= 4; life++ {
			t.Run(fmt.Sprintf("click %v, dies after write %d", click, life), func(t *testing.T) {
				openingLandsAfterANewSuspension(t, click, life)
			})
		}
	}
}

func openingLandsAfterANewSuspension(t *testing.T, click bool, life int) {
	t.Helper()
	f := revFixture(t)
	f.suspend()
	if !click {
		f.release()
		f.sites.set(true)
		f.age(3)
	}
	landed := false
	f.sites.onRoute = func() {
		f.suspend()
		// Not passOn: the row of the release is held by the server that stands in this step.
		f.age(3)
		f.server(-1).FinishUnsettled(context.Background())
		f.waitFor("the new suspension's row to be done", func() bool {
			var held int
			err := f.store.DB().QueryRow(`SELECT count(*) FROM due_work WHERE kind = 'account_close' AND lease_owner IS NOT NULL`).Scan(&held)
			return err == nil && held == 0
		})
		f.wantAllClosed()
		t.Logf("before the opening lands: rows %q", f.notes())
		landed = true
	}
	dying := f.server(life)
	if click {
		_, _ = dying.Unsuspend(context.Background(), revActor, testAliceID, "ok")
	} else {
		f.runPass(dying)
	}
	t.Logf("landed %v, rows %q, sites shut %v", landed, f.notes(), f.sites.isShut())
	f.sites.onRoute = nil
	next := f.server(-1)
	for _, minutes := range []int{3, 9, 60} {
		f.passOn(next, minutes)
	}
	if landed {
		f.wantAllClosed()
	}
}

// An app that cannot start is tried again for ever. While a try waits for its rollout the owner deploys the cure.
func TestTheOwnerCanDeployACureWhileTheirBrokenAppIsTriedAgain(t *testing.T) {
	f := revFixture(t)
	f.suspend()
	f.cluster.AppResumeErr = k8s.ErrAppRollout
	f.release()
	t.Logf("after the release: web %s, rows %q", f.app(suspendedApp).Status, f.notes())
	f.cluster.AppResumeErr = nil
	in, hold := make(chan struct{}), make(chan struct{})
	f.cluster.onResume = func() { close(in); <-hold }
	f.age(9)
	f.suspensions.FinishUnsettled(context.Background())
	select {
	case <-in:
	case <-time.After(time.Minute):
		t.Fatal("not tried again")
	}
	broken := suspendedApp
	if f.app(secondSuspendedApp).Status == "RESUMING" {
		broken = secondSuspendedApp
	}
	began := time.Now()
	_, err := f.deploys.DeployApp(context.Background(), suspendedProject, broken, carolID)
	t.Logf("the owner's deploy after %s: %v", time.Since(began).Round(time.Second), err)
	if errors.Is(err, service.ErrProjectOperationRunning) {
		t.Error("the owner is refused while the pass waits for the broken version")
	}
	close(hold)
	f.waitIdle()
}
