//go:build integration

package service

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// EXC-946 on a real platform database: what a scheduled deletion leaves on the project's own database.

func TestAnAddAfterACancelledDeletionIsAdmitted(t *testing.T) {
	svc, pg, pauser, legacy, container := legacyBeingScheduled(t, false)
	pauser.add = func() error { return nil }
	if _, err := svc.ScheduleDeletion(context.Background(), legacy.ProjectID, DeprovisionOptions{}); err != nil {
		t.Fatalf("schedule: %v", err)
	}
	if err := svc.CancelDeletion(context.Background(), legacy.ProjectID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if row, _ := pg.FindByProjectID(legacy.ProjectID); row.Status != string(domain.StatusPaused) {
		t.Fatalf("status %s after the cancel, want PAUSED", row.Status)
	}

	if _, err := svc.AddContainerDatabase(context.Background(), container.ID, testUser1, addRequestFor(svc, container.ID)); err != nil {
		t.Fatalf("add after the deletion was cancelled: %v", err)
	}
}

func scheduleDue(t *testing.T, pg *postgres.Store, projectID string, due time.Time) {
	t.Helper()
	row, _ := pg.FindByProjectID(projectID)
	row.Status, row.DeletionScheduledAt, row.DeletionDueAt = string(domain.StatusPendingDeletion), &due, &due
	if err := pg.Update(row); err != nil {
		t.Fatalf("schedule %s: %v", projectID, err)
	}
}

// The sibling was scheduled again after the project's own database and is due later: the store refuses the
// first's due delete, and the sweep leaves the sibling's id on its row.
func TestTheDueSweepNamesTheScheduledSiblingThatHoldsTheFirstDatabase(t *testing.T) {
	svc, pg, _, legacy, container := legacyBeingScheduled(t, false)
	second := addToContainer(t, svc, container.ID)
	unprotect(t, pg, second.ProjectID)
	now := svc.deletionClock()
	scheduleDue(t, pg, second.ProjectID, now.Add(time.Hour))
	scheduleDue(t, pg, legacy.ProjectID, now.Add(-time.Minute))

	report := svc.RunDueDeletions(context.Background())

	if len(report.Deleted) != 0 || len(report.Failed) != 0 {
		t.Fatalf("report %+v, want the first database left waiting, not failed", report)
	}
	row, _ := pg.FindByProjectID(legacy.ProjectID)
	if row.Status != string(domain.StatusPendingDeletion) || row.DeletionHeldBy != second.ProjectID {
		t.Fatalf("row %s held by %q, want it scheduled and held by %s", row.Status, row.DeletionHeldBy, second.ProjectID)
	}
}
