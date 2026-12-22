package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1111b: a typed confirmation deletes a project now, at the start or while its 7 days run, backups included.

func TestDeleteNowSkipsTheGraceAndPurgesBackups(t *testing.T) {
	h := newGraceHarness(t)

	if err := h.svc.DeleteNow(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
		t.Fatalf("DeleteNow: %v", err)
	}
	if h.row(t) != nil {
		t.Fatal("an ACTIVE project asked to go now has no grace period: its row must be gone")
	}
	if len(h.pauser.calls) != 0 {
		t.Fatalf("nothing is paused or backed up for a project that goes now: %v", h.pauser.calls)
	}
	if len(h.deleter.remaining()) != 0 {
		t.Fatal("delete now deletes the backups too")
	}
	if _, kept := h.retained.Items[graceProject]; kept {
		t.Fatal("deleted backups leave nothing to retain")
	}
}

func TestDeleteNowEndsAGracePeriodAlreadyRunning(t *testing.T) {
	h := newGraceHarness(t)
	ctx := context.Background()
	if _, err := h.svc.ScheduleDeletion(ctx, graceProject, DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	if row := h.row(t); row == nil || row.DeletionDeleteBackups {
		t.Fatalf("setup: want a pending deletion that keeps backups, got %+v", row)
	}

	stopper := &recordingStopper{pauser: h.pauser}
	h.svc.SetProjectWorkloadStopper(stopper)

	if err := h.svc.DeleteNow(ctx, graceProject, DeprovisionOptions{}); err != nil {
		t.Fatalf("DeleteNow: %v", err)
	}
	if len(stopper.stops) != 0 {
		t.Fatalf("a project stopped by its grace period is not stopped again: %v", stopper.stops)
	}
	if h.row(t) != nil {
		t.Fatal("the pending project must be gone before its due date")
	}
	if len(h.deleter.remaining()) != 0 {
		t.Fatal("backups kept by the first choice are deleted by the second")
	}
	if _, kept := h.retained.Items[graceProject]; kept {
		t.Fatal("no retained-backup record may be left behind")
	}
}

func TestDeleteNowStopsTheProjectsAppsFirst(t *testing.T) {
	h := newGraceHarness(t)
	stopper := &recordingStopper{pauser: h.pauser}
	h.svc.SetProjectWorkloadStopper(stopper)

	if err := h.svc.DeleteNow(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(stopper.stops) != 1 || stopper.stops[0] != graceProject {
		t.Fatalf("apps stopped = %v, want one stop of %s before the teardown", stopper.stops, graceProject)
	}
}

func TestDeleteNowRefusesAProtectedProjectAndStopsNothing(t *testing.T) {
	h := newGraceHarness(t)
	stopper := &recordingStopper{pauser: h.pauser}
	h.svc.SetProjectWorkloadStopper(stopper)
	row := h.row(t)
	on := true
	row.DeletionProtection = &on
	_ = h.store.Update(row)

	err := h.svc.DeleteNow(context.Background(), graceProject, DeprovisionOptions{})
	if !errors.Is(err, ErrDeletionProtected) {
		t.Fatalf("got %v, want ErrDeletionProtected", err)
	}
	if h.row(t) == nil || h.row(t).Status != "ACTIVE" || len(stopper.stops) != 0 {
		t.Fatalf("a protected project keeps running: row %+v, stops %v", h.row(t), stopper.stops)
	}
}

func TestDeleteNowWithoutABackupPurgerRefusesBeforeStoppingAnything(t *testing.T) {
	h := newGraceHarness(t)
	stopper := &recordingStopper{pauser: h.pauser}
	h.svc.SetProjectWorkloadStopper(stopper)
	h.svc.SetBackupPurger(nil)

	err := h.svc.DeleteNow(context.Background(), graceProject, DeprovisionOptions{})
	if !errors.Is(err, ErrBackupPurgeNotConfigured) {
		t.Fatalf("got %v, want ErrBackupPurgeNotConfigured", err)
	}
	if h.row(t) == nil || len(stopper.stops) != 0 {
		t.Fatal("the promise to delete the backups cannot be kept: nothing is touched")
	}
}

func TestDeleteNowStopFailureLeavesTheProjectAsItWas(t *testing.T) {
	h := newGraceHarness(t)
	stopper := &recordingStopper{pauser: h.pauser, stopErr: errors.New("apps would not stop")}
	h.svc.SetProjectWorkloadStopper(stopper)

	err := h.svc.DeleteNow(context.Background(), graceProject, DeprovisionOptions{})
	if !errors.Is(err, ErrDeletionStopFailed) {
		t.Fatalf("got %v, want ErrDeletionStopFailed", err)
	}
	if row := h.row(t); row == nil || row.Status != "ACTIVE" {
		t.Fatalf("row %+v, want ACTIVE and nothing deleted", row)
	}
}

func TestDeleteNowOfAMissingProjectIsNotFound(t *testing.T) {
	h := newGraceHarness(t)
	if err := h.svc.DeleteNow(context.Background(), "nope", DeprovisionOptions{}); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("got %v, want ErrProjectNotFound", err)
	}
}

func TestDeleteNowInBackgroundAnswersDeletingThenTheTeardownEndsIt(t *testing.T) {
	h := newGraceHarness(t)
	runs := []func(){}
	h.svc.SetBackgroundRunner(func(run func()) { runs = append(runs, run) })

	row, err := h.svc.DeleteNowInBackground(context.Background(), graceProject, DeprovisionOptions{})
	if err != nil || row == nil || row.Status != string(domain.StatusDeleting) {
		t.Fatalf("answer = %+v, %v; want the project DELETING", row, err)
	}
	if len(runs) != 1 {
		t.Fatalf("teardown runs = %d, want 1 started", len(runs))
	}
	runs[0]()
	if h.row(t) != nil || len(h.deleter.remaining()) != 0 {
		t.Fatal("the teardown removes the row and the backups")
	}
}

// The default is untouched: a plain DELETE still waits the 7 days and keeps the backups.
func TestAPlainDeleteStillWaitsSevenDaysAfterDeleteNowExists(t *testing.T) {
	h := newGraceHarness(t)
	scheduled, err := h.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})
	if err != nil || scheduled == nil || scheduled.DeletionDueAt == nil {
		t.Fatalf("got %v, %v; want a scheduled project", scheduled, err)
	}
	if !scheduled.DeletionDueAt.Equal(h.now.Add(7 * 24 * time.Hour)) {
		t.Fatalf("due %v, want 7 days out", scheduled.DeletionDueAt)
	}
	if len(h.deleter.remaining()) != 1 {
		t.Fatal("a plain delete keeps the backups")
	}
}
