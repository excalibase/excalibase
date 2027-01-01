package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/orgguard"
)

// A recorded delete asks about the owner's standing as a scheduled one does.
func TestASuspendedOwnerCannotCancelARecordedDelete(t *testing.T) {
	b := newBareLab(t)
	row, at := b.bare(t), b.svc.deletionClock().UTC()
	row.PauseReason, row.DeletionScheduledAt = PauseReasonDeletion, &at
	if err := b.store.Update(row); err != nil {
		t.Fatal(err)
	}
	if now, _ := b.store.FindByProjectID(row.ProjectID); !bareDeletionRecorded(now) {
		t.Fatal("not a recorded delete without a database")
	}
	suspendedOwnerGuard(b.svc, row.OrgID)
	err := b.svc.CancelDeletion(context.Background(), row.ProjectID)
	now, _ := b.store.FindByProjectID(row.ProjectID)
	if !errors.Is(err, orgguard.ErrOrgSuspended) || !bareDeletionRecorded(now) {
		t.Fatalf("told %v; still recorded %t", err, bareDeletionRecorded(now))
	}
}
