//go:build integration

package handler

import (
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// The click read the app as paused while its deploy was ending, and said done: the app runs on a suspended account.
func TestThePassClosesAnAppTheClickMissed(t *testing.T) {
	for _, ended := range []string{apphost.StatusRunning, apphost.StatusFailed} {
		f := revFixture(t)
		if _, err := f.deploys.PauseApp(t.Context(), suspendedProject, suspendedApp); err != nil {
			t.Fatal(err)
		}
		f.suspend()
		f.sql(`UPDATE apps SET status = $1, doc = doc || jsonb_build_object('status', $1::text) WHERE id = $2`, ended, suspendedApp)
		if got := f.app(suspendedApp); got.Status != ended || got.StoppedBy != "" {
			t.Fatalf("case does not hold: %s by %q", got.Status, got.StoppedBy)
		}
		f.cluster.Calls = nil
		f.passOn(f.suspensions, 3)
		got := f.app(suspendedApp)
		asked := slices.ContainsFunc(f.cluster.Calls, func(c string) bool { return len(c) > 16 && c[:16] == "PauseAppWorkload" })
		t.Logf("%s: after the pass %s by %q, cluster asked %v, row %q", ended, got.Status, got.StoppedBy, asked, f.dueRow())
		if got.Status != apphost.StatusStopped || got.StoppedBy != apphost.StopBySuspension || !asked {
			t.Errorf("a suspended account's app is still %s", got.Status)
		}
	}
}
