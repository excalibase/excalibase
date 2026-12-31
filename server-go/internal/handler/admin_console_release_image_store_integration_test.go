//go:build integration

package handler

import (
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// Both apps are healthy. The image store is away while the account is released and comes back after three starts.
// Then hours pass, and staff clicks release again.
func TestAHealthyAppOpensAfterTheImageStoreWasAway(t *testing.T) {
	f := revFixture(t)
	f.suspend()
	f.cluster.AppResumeErr = fmt.Errorf("%w: web ErrImagePull: 503", k8s.ErrAppRollout)
	f.release()
	f.passOn(f.suspensions, 3)
	f.passOn(f.suspensions, 9)
	t.Logf("the store is back: %d starts of web, status %s, rows %q", f.starts(suspendedApp), f.app(suspendedApp).Status, f.notes())
	f.cluster.AppResumeErr = nil
	for range 3 {
		f.passOn(f.suspensions, 60)
	}
	if got := f.app(suspendedApp).Status; got != apphost.StatusRunning {
		t.Errorf("3 hours after the store came back the healthy app is %s, rows %q", got, f.notes())
	}
	f.release()
	f.passOn(f.suspensions, 9)
	if got := f.app(suspendedApp).Status; got != apphost.StatusRunning {
		t.Errorf("staff released again: still %s, %d starts", got, f.starts(suspendedApp))
	}
}
