//go:build integration

package postgres

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/service"
)

type planDisk int64

func (p planDisk) MaxDiskBytes(context.Context, string) (int64, error) { return int64(p), nil }

func refusedAtOnce(t *testing.T, project string, both []*service.AppDeployService) {
	t.Helper()
	var all sync.WaitGroup
	for range 3 {
		for _, svc := range both {
			all.Go(func() {
				if _, err := svc.ResumeApp(context.Background(), project, cutApp, "u1"); err == nil {
					t.Error("started above its plan")
				}
			})
		}
	}
	all.Wait()
}

// A paused app whose disk is above its plan: every start is refused, by its owner or by new
// credit, the app stays paused under the same name, and it starts once the plan holds its disk.
func TestAnAppAboveItsPlanStaysPausedUntilThePlanHoldsItsDisk(t *testing.T) {
	r := newCutRig(t, "dg1", "")
	r.creditStop(r.workload.apps)
	r.is(t, "stopped for credit", apphost.StatusStopped, apphost.StopByCredit)
	fund(t, r.store, r.org, 5)
	if _, err := r.store.seed().Exec(`UPDATE apps SET doc = doc || '{"disk":{"mountPath":"/data","size":"5Gi"}}' WHERE id = $1`, cutApp); err != nil {
		t.Fatal(err)
	}
	both := []*service.AppDeployService{r.first, r.workload.apps}
	plan := func(bytes planDisk) {
		for _, svc := range both {
			svc.SetDiskLimits(bytes)
		}
	}
	plan(1 << 30)
	r.kube.Calls = nil
	refusedAtOnce(t, r.project, both)
	// The credit pass names why it did not start the app; its owner gets that mail.
	if err := zeroEnforcer(r.store, r.workload, zeroGate()).Pass(context.Background()); err == nil || !strings.Contains(err.Error(), "larger than the plan allows") {
		t.Errorf("the credit pass: %v", err)
	}
	r.is(t, "refused", apphost.StatusStopped, apphost.StopByCredit)
	if _, err := r.store.seed().Exec(`UPDATE apps SET status = 'RESUMING' WHERE id = $1`, cutApp); err != nil {
		t.Fatal(err)
	}
	if _, err := r.workload.apps.ResumeApp(context.Background(), r.project, cutApp, "u1"); !errors.Is(err, apphost.ErrDiskAbovePlan) {
		t.Errorf("a cut-off start: %v", err)
	}
	r.is(t, "a cut-off start that is refused", apphost.StatusStopped, "")
	if slices.ContainsFunc(r.kube.Calls, func(c string) bool {
		return strings.Contains(c, "CopyAppDisk") || strings.Contains(c, "DeleteOtherAppDisks")
	}) {
		t.Errorf("a disk was touched: %v", r.kube.Calls)
	}
	plan(5 << 30)
	if _, err := r.workload.apps.ResumeApp(context.Background(), r.project, cutApp, "u1"); err != nil {
		t.Errorf("with a plan that holds it: %v", err)
	}
	r.is(t, "started", apphost.StatusRunning, "")
}
