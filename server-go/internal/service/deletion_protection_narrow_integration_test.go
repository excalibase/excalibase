//go:build integration

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// afterTheLook is the platform's store that runs do once, when the click has read the project and not written yet.
type afterTheLook struct {
	*postgres.Store
	do func()
}

func (s *afterTheLook) FindByProjectID(projectID string) (*domain.DatabaseInstance, error) {
	row, err := s.Store.FindByProjectID(projectID)
	runOnce(&s.do)
	return row, err
}

// A delete recorded while the owner switches the protection stays recorded, so another server can finish it when the
// one at work is lost.
func TestSwitchingProtectionKeepsADeletionRecordedMeanwhile(t *testing.T) {
	w := newDeleteNowWorld(t)
	unprotect(t, w.pg, w.project)
	w.svc.store = &afterTheLook{Store: w.pg, do: func() {
		row, at := readRow(t, w), w.svc.deletionClock().UTC()
		row.DeletionScheduledAt, row.DeletionDeleteBackups, row.PauseReason = &at, true, PauseReasonDeletion
		if err := w.pg.UpdateIfStatus(row, row.Status); err != nil {
			t.Error(err)
		}
	}}

	if err := w.svc.SetDeletionProtection(w.project, false); err != nil {
		t.Fatal(err)
	}
	row := readRow(t, w)
	if row.DeletionScheduledAt == nil || !row.DeletionDeleteBackups || row.PauseReason != PauseReasonDeletion || isProtected(row) {
		t.Fatalf("asked for at %v, backups too %t, reason %q, protected %t; want the deletion still on record",
			row.DeletionScheduledAt, row.DeletionDeleteBackups, row.PauseReason, isProtected(row))
	}
}

// The switch itself: both ways on a running project, and refused once the project has moved on.
func TestSwitchingProtectionOnARealStore(t *testing.T) {
	w := newDeleteNowWorld(t)
	for _, on := range []bool{false, true, false} {
		if err := w.svc.SetDeletionProtection(w.project, on); err != nil || isProtected(readRow(t, w)) != on {
			t.Fatalf("switch to %t: %v, protected %t", on, err, isProtected(readRow(t, w)))
		}
	}
	w.svc.store = &afterTheLook{Store: w.pg, do: func() {
		if _, err := w.svc.ScheduleDeletion(context.Background(), w.project, DeprovisionOptions{}); err != nil {
			t.Error(err)
		}
	}}
	err := w.svc.SetDeletionProtection(w.project, true)
	if !errors.Is(err, ErrScheduledForDeletion) || isProtected(readRow(t, w)) {
		t.Fatalf("scheduled since: %v, protected %t; want ErrScheduledForDeletion", err, isProtected(readRow(t, w)))
	}
}
