package service

import (
	"context"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestAProjectBeingDeletedSaysSoWhileItIsBusy(t *testing.T) {
	h := newGraceHarness(t)
	row := h.row(t)
	now := h.now
	row.Status, row.PauseReason, row.DeletionScheduledAt = string(domain.StatusPausing), PauseReasonDeletion, &now
	if err := h.store.Update(row); err != nil {
		t.Fatal(err)
	}
	defer heldByAPause(t, h.svc.claimer())()
	_, _, err := h.svc.holdProject(context.Background(), graceProject, OperationMaintenance, anyStatus)
	if err == nil || !strings.Contains(err.Error(), "being deleted") {
		t.Errorf("told %v", err)
	}
}

func TestACancelOfARecordedDeleteIsRefusedBesideAnOpenJob(t *testing.T) {
	b := newBareLab(t)
	b.record(t)
	b.svc.SetOperationClaimer(withJob(newInProcessOperationClaimer(), true))
	if err := b.svc.CancelDeletion(context.Background(), bareProject); err == nil {
		t.Errorf("told cancelled beside an open job, which goes on with the delete")
	}
	b.svc.SetOperationClaimer(withJob(newInProcessOperationClaimer(), false))
	if err := b.svc.CancelDeletion(context.Background(), bareProject); err != nil || bareDeletionRecorded(b.bare(t)) {
		t.Errorf("with no job: %v", err)
	}
}
