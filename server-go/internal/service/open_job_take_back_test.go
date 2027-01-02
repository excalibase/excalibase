package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A delete that is only recorded is taken back as a scheduled one is: past its open job, also one staff hold, for the
// state RESUMING is newer than the job's word. While our database is older nobody can promise that the project stays.
func TestARecordedDeleteIsTakenBackBesideItsOpenJob(t *testing.T) {
	ctx := context.Background()
	for _, account := range []bool{false, true} {
		l := newGoesOnLab(t)
		older, c := true, openJobs(false, true, nil)
		c.RefusesDelete = func(context.Context, string) (bool, error) { return true, nil }
		c.Older = func(context.Context) (bool, error) { return older, nil }
		l.svc.deletionClaimer, l.pauses.claimer = c, c
		row, at := l.row(t), time.Now().UTC()
		row.Status, row.PauseReason, row.DeletionScheduledAt = string(domain.StatusPaused), PauseReasonDeletion, &at
		if err := l.store.Update(row); err != nil {
			t.Fatal(err)
		}
		takeBack := l.svc.CancelDeletion
		if account {
			takeBack = l.svc.CancelAccountsDeletion
		}
		if err := takeBack(ctx, graceProject); !errors.Is(err, ErrPlatformDatabaseOlder) || !deletionRecorded(l.row(t)) {
			t.Errorf("account %v, our database is older: %v, left %s", account, err, l.row(t).Status)
		}
		older = false
		if err := l.pauses.Resume(ctx, graceProject); !errors.Is(err, ErrProjectOperationRunning) {
			t.Errorf("a resume beside the job: %v", err)
		}
		if err := takeBack(ctx, graceProject); err != nil {
			t.Errorf("account %v: %v", account, err)
		}
		if got := l.row(t); got.Status != string(domain.StatusActive) || got.DeletionScheduledAt != nil {
			t.Errorf("account %v: left %s, recorded %v", account, got.Status, got.DeletionScheduledAt)
		}
	}
}
