package dockerapps

import (
	"context"
	"testing"
	"time"
)

// EXC-844: existing containers keep an executable disk until they are made again, so the reconcile pass
// lists them; the rollout is finished when the list is empty.
func TestReconcileListsRunningAppsWhoseDiskIsNotNoexecUntilTheyAreRecreated(t *testing.T) {
	h := noexecHarness(t)
	h.engine.toolOutput = func([]string) (string, int) { return "", 0 }
	ctx := context.Background()
	app := diskApp()
	h.rt.opts.DiskNoexec = false
	if err := h.rt.CreateAppDisk(ctx, testDB, app, "", diskJobs); err != nil {
		t.Fatal(err)
	}
	h.rollout(app, "dep-1")
	h.rt.opts.DiskNoexec = true

	_ = h.rt.Reconcile(ctx)
	got := h.rt.ExecDiskApps()
	if len(got) != 1 || got[0].AppID != "app-01" || got[0].ProjectID == "" {
		t.Fatalf("listed %+v, want the app whose container predates noexec", got)
	}

	if err := h.rt.PauseAppWorkload(ctx, testDB, "app-01"); err != nil {
		t.Fatal(err)
	}
	_ = h.rt.Reconcile(ctx)
	if got := h.rt.ExecDiskApps(); len(got) != 0 {
		t.Errorf("a paused app is replaced at resume and is not listed: %+v", got)
	}
	if err := h.rt.ResumeAppWorkload(ctx, testDB, "app-01", app.Name, app.Tier, time.Second); err != nil {
		t.Fatal(err)
	}
	_ = h.rt.Reconcile(ctx)
	if got := h.rt.ExecDiskApps(); len(got) != 0 {
		t.Errorf("the recreated container is still listed: %+v", got)
	}
}

func TestAnAppWithoutADiskIsNeverListedAndNothingIsListedWhereNoexecIsOff(t *testing.T) {
	h := newHarness(t, nil)
	h.engine.toolOutput = func([]string) (string, int) { return "", 0 }
	app := diskApp()
	if err := h.rt.CreateAppDisk(context.Background(), testDB, app, "", diskJobs); err != nil {
		t.Fatal(err)
	}
	h.rollout(app, "dep-1")
	_ = h.rt.Reconcile(context.Background())
	if got := h.rt.ExecDiskApps(); len(got) != 0 {
		t.Errorf("listed %+v where the runtime does not mount noexec", got)
	}
}
