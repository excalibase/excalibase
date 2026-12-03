//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func maintenanceRun(id, projectID string, window time.Time) *domain.MaintenanceUpdate {
	return &domain.MaintenanceUpdate{
		ID: id, ProjectID: projectID, Engine: string(domain.PostgreSQL), Major: "17",
		FromImage: "registry.example/pg:17@sha256:aa", ToImage: "registry.example/pg:17@sha256:bb", Window: window,
	}
}

func TestMaintenanceUpdates_OneRunningPerProject(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	seedUpgradeProject(t, store, "mt-one", "17")
	first := time.Date(2026, 11, 29, 2, 0, 0, 0, time.UTC)

	if err := store.StartMaintenanceUpdate(ctx, maintenanceRun("m-1", "mt-one", first)); err != nil {
		t.Fatalf("start: %v", err)
	}
	err := store.StartMaintenanceUpdate(ctx, maintenanceRun("m-2", "mt-one", first.AddDate(0, 0, 7)))
	if !errors.Is(err, storage.ErrMaintenanceUpdateRunning) {
		t.Fatalf("second start while running = %v, want ErrMaintenanceUpdateRunning", err)
	}
}

func TestMaintenanceUpdates_WindowServedOnce(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	seedUpgradeProject(t, store, "mt-win", "17")
	window := time.Date(2026, 11, 29, 2, 0, 0, 0, time.UTC)

	if err := store.StartMaintenanceUpdate(ctx, maintenanceRun("w-1", "mt-win", window)); err != nil {
		t.Fatal(err)
	}
	if done, err := store.FinishMaintenanceUpdate(ctx, "w-1", domain.MaintenanceRolledBack, "unhealthy", time.Now()); err != nil || !done {
		t.Fatalf("finish = %v, %v", done, err)
	}
	err := store.StartMaintenanceUpdate(ctx, maintenanceRun("w-2", "mt-win", window))
	if !errors.Is(err, storage.ErrMaintenanceWindowServed) {
		t.Fatalf("same window again = %v, want ErrMaintenanceWindowServed", err)
	}
	if err := store.StartMaintenanceUpdate(ctx, maintenanceRun("w-3", "mt-win", window.AddDate(0, 0, 7))); err != nil {
		t.Fatalf("next week: %v", err)
	}
}

func TestMaintenanceUpdates_FinishOnlyWhileRunningAndListed(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	seedUpgradeProject(t, store, "mt-fin", "17")
	window := time.Date(2026, 11, 29, 2, 0, 0, 0, time.UTC)
	if err := store.StartMaintenanceUpdate(ctx, maintenanceRun("f-1", "mt-fin", window)); err != nil {
		t.Fatal(err)
	}
	running, err := store.RunningMaintenanceUpdates(ctx)
	if err != nil || len(running) != 1 || running[0].ID != "f-1" {
		t.Fatalf("running = %+v, %v", running, err)
	}
	if done, _ := store.FinishMaintenanceUpdate(ctx, "f-1", domain.MaintenanceCompleted, "", time.Now()); !done {
		t.Fatal("first finish should apply")
	}
	if done, _ := store.FinishMaintenanceUpdate(ctx, "f-1", domain.MaintenanceFailed, "late", time.Now()); done {
		t.Fatal("a finished update must not be finished again")
	}
	runs, err := store.MaintenanceUpdates(ctx, "mt-fin", 10)
	if err != nil || len(runs) != 1 || runs[0].Status != domain.MaintenanceCompleted || runs[0].FinishedAt == nil {
		t.Fatalf("runs = %+v, %v", runs, err)
	}
}

func TestMaintenanceUpdates_ADatabaseWithNoSettingStaysIn(t *testing.T) {
	store := testStore(t)
	seedUpgradeProject(t, store, "mt-default", "17")
	inst, err := store.FindByProjectID("mt-default")
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if inst.AutoMinorVersionUpgrade == nil || !*inst.AutoMinorVersionUpgrade {
		t.Fatalf("a new database was not stored as taking part: %v", inst.AutoMinorVersionUpgrade)
	}
	out := false
	inst.AutoMinorVersionUpgrade = &out
	if err := store.Update(inst); err != nil {
		t.Fatalf("update: %v", err)
	}
	again, _ := store.FindByProjectID("mt-default")
	if domain.TakesPartInMaintenance(again) {
		t.Fatalf("the opt-out was not kept: %v", again.AutoMinorVersionUpgrade)
	}
}

func TestMaintenanceUpdates_SkipReasonIsKeptReplacedAndCleared(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	seedUpgradeProject(t, store, "mt-skip", "17")
	if skip, err := store.MaintenanceSkip(ctx, "mt-skip"); err != nil || skip != nil {
		t.Fatalf("before any skip: %+v %v", skip, err)
	}
	at := time.Date(2026, 11, 29, 2, 0, 0, 0, time.UTC)
	for _, reason := range []string{"no completed backup yet", "a backup is running"} {
		if err := store.RecordMaintenanceSkip(ctx, "mt-skip", reason, at); err != nil {
			t.Fatalf("record: %v", err)
		}
	}
	skip, err := store.MaintenanceSkip(ctx, "mt-skip")
	if err != nil || skip == nil || skip.Reason != "a backup is running" || !skip.At.Equal(at) {
		t.Fatalf("skip = %+v %v, want the second reason", skip, err)
	}
	if err := store.ClearMaintenanceSkip(ctx, "mt-skip"); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if skip, _ = store.MaintenanceSkip(ctx, "mt-skip"); skip != nil {
		t.Fatalf("still there after clear: %+v", skip)
	}
}

// seedOptedOut creates a project whose stored setting reads as opted out.
func seedOptedOut(t *testing.T, store *Store, projectID, window string) {
	t.Helper()
	seedUpgradeProject(t, store, projectID, "17")
	off := false
	inst, _ := store.FindByProjectID(projectID)
	inst.AutoMinorVersionUpgrade = &off
	inst.MaintenanceWindow = window
	if err := store.Update(inst); err != nil {
		t.Fatalf("update %s: %v", projectID, err)
	}
}

func TestMaintenanceUpdates_DefaultBackfillNeverOverridesAnOwnersChoice(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	// Earlier tests share the database and may have run the one-shot already: reset its marker.
	if _, err := store.seed().ExecContext(ctx, `DELETE FROM maintenance_default_backfill`); err != nil {
		t.Fatalf("reset marker: %v", err)
	}
	seedOptedOut(t, store, "mt-bf-oldpod", "")
	seedOptedOut(t, store, "mt-bf-oldpod-window", "monday 04:00")
	seedOptedOut(t, store, "mt-bf-chose", "")
	if err := store.RecordMaintenanceChoice(ctx, "mt-bf-chose", time.Now()); err != nil {
		t.Fatalf("record choice: %v", err)
	}
	if _, err := store.BackfillMaintenanceDefault(ctx); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	for _, id := range []string{"mt-bf-oldpod", "mt-bf-oldpod-window"} {
		inst, _ := store.FindByProjectID(id)
		if inst.AutoMinorVersionUpgrade == nil || !*inst.AutoMinorVersionUpgrade {
			t.Errorf("%s: an old pod's false with no recorded choice stayed out", id)
		}
	}
	chose, _ := store.FindByProjectID("mt-bf-chose")
	if domain.TakesPartInMaintenance(chose) {
		t.Errorf("an owner's recorded opt-out was switched back on")
	}
	again := false
	oldpod, _ := store.FindByProjectID("mt-bf-oldpod")
	oldpod.AutoMinorVersionUpgrade = &again
	_ = store.Update(oldpod)
	if moved, err := store.BackfillMaintenanceDefault(ctx); err != nil || moved != 0 {
		t.Fatalf("second run moved %d, err %v", moved, err)
	}
	if left, _ := store.FindByProjectID("mt-bf-oldpod"); domain.TakesPartInMaintenance(left) {
		t.Errorf("the second run changed a row")
	}
}
