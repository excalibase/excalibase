//go:build integration

package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A delete that is recorded and not scheduled yet: the sentence says "cancel", so the cancel works.
func TestCancelOfARecordedDelete(t *testing.T) {
	lab := newCancelledAccountLab(t)
	if _, err := lab.pg.DB().Exec(`UPDATE database_instances SET status='PAUSED', pause_reason='deletion', deletion_scheduled_at=now()`); err != nil {
		t.Fatal(err)
	}
	if err := lab.svc.CancelDeletion(context.Background(), graceProject); err != nil {
		t.Fatal(err)
	}
	row, _ := lab.pg.FindByProjectID(graceProject)
	t.Logf("after: %s, reason %q, scheduled %v, protected %t", row.Status, row.PauseReason, row.DeletionScheduledAt, isProtected(row))
	if row.Status != string(domain.StatusActive) || row.PauseReason != "" || row.DeletionScheduledAt != nil {
		t.Fail()
	}
}

// firstClaim lets the deletion's pass finish between the cancel's look at the row and its lease.
type firstClaim struct {
	ProjectOperationClaimer
	before func()
}

func (f *firstClaim) Claim(ctx context.Context, id string, op ProjectOperation) (func(), bool, error) {
	if run := f.before; run != nil {
		f.before = nil
		run()
	}
	return f.ProjectOperationClaimer.Claim(ctx, id, op)
}

// The delete's pass finishes between the cancel's look at the row and its lease.
func TestACancelBesideTheScheduleNeverLeavesTheDeleteOn(t *testing.T) {
	for name, bare := range map[string]bool{"database": false, "none": true} {
		t.Run(name, func(t *testing.T) { cancelBesideTheSchedule(t, bare) })
	}
}

// recordedDelete is an account's lab with one delete on record and no account deletion.
func recordedDelete(t *testing.T, bare bool) cancelledAccountLab {
	t.Helper()
	lab := newCancelledAccountLab(t)
	status := "PAUSED"
	if bare {
		status = "ACTIVE"
	}
	for _, q := range []string{`DELETE FROM account_deletions`, `UPDATE users SET active = true`} {
		if _, err := lab.pg.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := lab.pg.DB().Exec(`UPDATE database_instances SET status=$1, no_database=$2, pause_reason='deletion', deletion_scheduled_at=now()`, status, bare); err != nil {
		t.Fatal(err)
	}
	return lab
}

func cancelBesideTheSchedule(t *testing.T, bare bool) {
	t.Helper()
	ctx := context.Background()
	lab := recordedDelete(t, bare)
	slip := &firstClaim{ProjectOperationClaimer: NewAdvisoryOperationClaimer(lab.pg.LifecycleLock)}
	lab.svc.SetOperationClaimer(slip)
	lab.pauses.claimer = slip
	var passErr error
	slip.before = func() {
		if bare {
			passErr = lab.svc.finishBareDeletion(ctx, graceProject)
		} else {
			passErr = lab.svc.scheduleRecordedDeletion(ctx, graceProject)
		}
	}
	err := lab.svc.CancelDeletion(ctx, graceProject)
	row, _ := lab.pg.FindByProjectID(graceProject)
	t.Logf("pass: %v; cancel told: %v; status %s, due %v", passErr, err, row.Status, row.DeletionDueAt)
	if passErr != nil {
		t.Fatal("the pass did not schedule")
	}
	if err == nil && row.Status == string(domain.StatusPendingDeletion) {
		t.Fatal("told cancelled, and still deleted when due")
	}
}

// A cancel while the delete's stop still holds the project is told to try again, and then brings the project back.
func TestACancelWhileTheStopStillRunsIsToldToTryAgain(t *testing.T) {
	ctx := context.Background()
	lab := newCancelledAccountLab(t)
	claims := NewAdvisoryOperationClaimer(lab.pg.LifecycleLock)
	lab.svc.SetOperationClaimer(claims)
	lab.pauses.claimer = claims
	if _, err := lab.pg.DB().Exec(`UPDATE database_instances SET status='PAUSING', pause_reason='deletion', deletion_scheduled_at=now()`); err != nil {
		t.Fatal(err)
	}
	release, ok, err := claims.Claim(ctx, graceProject, OperationPause)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	err = lab.svc.CancelDeletion(ctx, graceProject)
	release()
	if !errors.Is(err, ErrProjectOperationRunning) || !strings.Contains(err.Error(), "again in a few minutes") {
		t.Fatalf("told %v", err)
	}
	if err := lab.svc.CancelDeletion(ctx, graceProject); err != nil {
		t.Fatal(err)
	}
	if row, _ := lab.pg.FindByProjectID(graceProject); row.DeletionScheduledAt != nil || row.PauseReason != "" {
		t.Errorf("still marked: %s %q", row.Status, row.PauseReason)
	}
}
