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

// A record that cannot be read stops the network pass; it must not stop the count of executable disks, and
// a failed scan must say the list is stale instead of reading as none.
func TestTheExecDiskScanRunsAlthoughTheNetworkPassFailsAndMarksAFailureStale(t *testing.T) {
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
	if scan := h.rt.ExecDiskScan(); !scan.ScannedAt.IsZero() {
		t.Fatalf("a scan before any pass: %+v", scan)
	}
	h.rt.opts.RoutesDir = "/nonexistent-routes-dir/never"
	_ = h.rt.Reconcile(ctx)
	if scan := h.rt.ExecDiskScan(); len(scan.Apps) != 1 || scan.ScannedAt.IsZero() || scan.Stale {
		t.Fatalf("the scan did not run beside a failing network pass: %+v", scan)
	}
	h.engine.failList = true
	_ = h.rt.Reconcile(ctx)
	if scan := h.rt.ExecDiskScan(); !scan.Stale || len(scan.Apps) != 1 {
		t.Errorf("a failed scan must be stale and keep the last list: %+v", scan)
	}
}

// ExecDiskApps is what the last successful scan found, in a stable order; empty when noexec is off here.
func (r *Runtime) ExecDiskApps() []ExecDiskApp { return r.ExecDiskScan().Apps }
