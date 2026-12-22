package accountdelete

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type fakeAuditor struct {
	actions []string
	details []map[string]any
}

func (a *fakeAuditor) Audit(_ context.Context, action, _, _ string, details map[string]any) {
	a.actions = append(a.actions, action)
	a.details = append(a.details, details)
}

// latest is the later of two times.
func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// A retry cancels only the deletion the restore set out to cancel: one with another due date is the user's own.
func TestCancel_RetryLeavesALaterDeletion(t *testing.T) {
	h := newHarness(soloHoldings())
	ctx := context.Background()
	first := testNow.Add(GracePeriod)
	h.projects.due = &first
	if _, err := h.svc.Request(ctx, testUser, false); err != nil {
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
	if _, err := h.svc.Request(ctx, testUser, false); err != nil {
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

// stopOutrunByACancel makes the schedule's stop outlive its lease: the cancel goes through while the project is
// still stopping, and the stop then marks it pending deletion.
func stopOutrunByACancel(t *testing.T, h *harness) {
	ctx := context.Background()
	h.svc.SetBackground(func(func()) {})
	if _, err := h.svc.Request(ctx, testUser, false); err != nil {
		t.Fatal(err)
	}
	h.projects.duringSchedule = func() {
		h.projects.status[testProj] = string(domain.StatusPausing)
		h.store.busy = false
		if _, err := h.svc.Cancel(ctx, h.mail.cancelToken); err != nil {
			t.Fatal(err)
		}
	}
}

// The schedule's release fails once after the cancel outran its stop: it is tried again, so the due date the
// schedule set reaches the restore and the sweep brings the project back.
func TestService_FailedReleaseIsRetried(t *testing.T) {
	h := newHarness(soloHoldings())
	h.svc.SetRetryWait(0)
	stopOutrunByACancel(t, h)
	h.store.releaseFailures = 1
	h.svc.RunDue(context.Background())
	h.svc.RunDue(context.Background())
	if h.store.releaseCalls != 2 || !slices.Contains(h.projects.restored, testProj) {
		t.Fatalf("releases %d restored %v: the failed release was not tried again", h.store.releaseCalls, h.projects.restored)
	}
}

// The schedule never released (its process died once the stop was done): no due date was recorded. The restore
// still cancels the deletion, which was scheduled before the cancelled deletion's schedules could have ended.
func TestService_RestoreCancelsTheDeletionOfAScheduleThatNeverReleased(t *testing.T) {
	h := newHarness(soloHoldings())
	h.svc.SetRetryWait(0)
	stopOutrunByACancel(t, h)
	h.store.releaseFailures = -1
	h.svc.RunDue(context.Background())
	h.svc.RunDue(context.Background())
	if !slices.Contains(h.projects.restored, testProj) {
		t.Fatalf("restored %v: the deletion of a schedule that never released was left", h.projects.restored)
	}
}

// With no date recorded, a deletion scheduled once the cancelled deletion's schedules had ended is the user's own.
func TestService_RestoreLeavesAnUnrecordedDeletionScheduledAfterTheSchedulesEnded(t *testing.T) {
	h := newHarness(soloHoldings())
	h.svc.SetRetryWait(0)
	stopOutrunByACancel(t, h)
	h.store.releaseFailures = -1
	h.svc.RunDue(context.Background())
	later := testNow.Add(3 * DefaultLease)
	h.projects.scheduledAt = &later
	h.svc.RunDue(context.Background())
	if len(h.projects.restored) != 0 {
		t.Fatalf("restored %v: a deletion scheduled after every schedule had ended was cancelled", h.projects.restored)
	}
}
