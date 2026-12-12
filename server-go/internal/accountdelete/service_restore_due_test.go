package accountdelete

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A retry cancels only the deletion the restore set out to cancel: one with another due date is the user's own.
func TestCancel_RetryLeavesALaterDeletion(t *testing.T) {
	h := newHarness(soloHoldings())
	ctx := context.Background()
	first := testNow.Add(GracePeriod)
	h.projects.due = &first
	if _, err := h.svc.Request(ctx, testUser); err != nil {
		t.Fatal(err)
	}
	h.projects.restoreErr = errors.New("project limit reached")
	if _, err := h.svc.Cancel(ctx, h.mail.cancelToken); err != nil {
		t.Fatal(err)
	}
	h.store.stale[0].RestoreDue = h.store.restoreDue
	later := first.Add(time.Hour)
	h.projects.due = &later
	h.svc.RunDue(ctx)
	if len(h.projects.restored) != 0 || h.store.restoring {
		t.Fatalf("restored %v restoring %v: a later deletion was cancelled", h.projects.restored, h.store.restoring)
	}
}

// The cancel outran the deletion's stop: its first pass found the project still stopping and cancelled nothing.
// The stop then finished, and the user, whose account is on again, cancelled that deletion and deleted the
// project again. The sweep's retry cancels only the date the account deletion set, not the user's own.
func TestCancel_RetryLeavesADeletionMadeAfterAStopTheCancelOutran(t *testing.T) {
	h := newHarness(soloHoldings())
	ctx := context.Background()
	h.svc.SetBackground(func(func()) {})
	if _, err := h.svc.Request(ctx, testUser); err != nil {
		t.Fatal(err)
	}
	first := testNow.Add(GracePeriod)
	h.projects.due = &first
	h.projects.duringSchedule = func() {
		h.projects.status[testProj] = string(domain.StatusPausing)
		h.store.busy = false
		if _, err := h.svc.Cancel(ctx, h.mail.cancelToken); err != nil {
			t.Fatal(err)
		}
	}
	h.svc.RunDue(ctx)
	if !h.store.restoring || len(h.projects.restored) != 0 {
		t.Fatalf("restoring %v restored %v: the cancel's first pass must find the project stopping", h.store.restoring, h.projects.restored)
	}
	later := first.Add(time.Hour)
	h.projects.due = &later
	h.svc.RunDue(ctx)
	if len(h.projects.restored) != 0 || h.store.restoring {
		t.Fatalf("restored %v restoring %v: the retry cancelled the user's own later deletion", h.projects.restored, h.store.restoring)
	}
}
