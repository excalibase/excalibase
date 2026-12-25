package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1260: an account deletion has nobody left to ask, so a last backup that cannot be made does not hold it
// past a day of tries, nor past the day the account was promised to be gone.

type leavingAccount struct {
	day     time.Time
	pending bool
}

func (a leavingAccount) AccountDeletionDay(context.Context, string) (time.Time, bool, error) {
	return a.day, a.pending, nil
}

type accountLab struct {
	t       *testing.T
	svc     *ProvisioningService
	pauses  *PauseService
	store   *storage.FileSystemStore
	backups *unmakeableBackups
	day     time.Time
}

func newAccountLab(t *testing.T, backups *unmakeableBackups, left time.Duration) *accountLab {
	t.Helper()
	svc, store := newUnmakeableBackupLab(t, backups)
	lab := &accountLab{t: t, svc: svc, pauses: svc.deletionPauser.(*PauseService), store: store, backups: backups,
		day: time.Now().Add(left).UTC()}
	lab.pauses.SetAccountDeletions(leavingAccount{day: lab.day, pending: true})
	return lab
}

// pass is one pass of the account deletion's sweep over the project.
func (l *accountLab) pass() error {
	_, err := l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})
	return err
}

// age moves the first try back, as time passing would.
func (l *accountLab) age(by time.Duration) {
	l.t.Helper()
	row := requireStatus(l.t, l.store, domain.StatusPausing)
	first := row.DeletionScheduledAt.Add(-by)
	row.DeletionScheduledAt = &first
	if row.PauseBackupAt != nil {
		row.PauseBackupAt = &domain.FlexTime{Time: row.PauseBackupAt.Add(-by)}
	}
	if err := l.store.Update(row); err != nil {
		l.t.Fatal(err)
	}
}

func (l *accountLab) waits() {
	l.t.Helper()
	if err := l.pass(); !errors.Is(err, ErrDeletionContinues) {
		l.t.Fatalf("err = %v, want it to go on by itself", err)
	}
}

func (l *accountLab) scheduled() *domain.DatabaseInstance {
	l.t.Helper()
	if err := l.pass(); err != nil {
		l.t.Fatalf("schedule: %v", err)
	}
	return requireStatus(l.t, l.store, domain.StatusPendingDeletion)
}

func (l *accountLab) goneOnTheDay() {
	l.t.Helper()
	l.svc.deletionNow = func() time.Time { return l.day.Add(time.Second) }
	if got := l.svc.RunDueDeletions(context.Background()); len(got.Deleted) != 1 {
		l.t.Fatalf("deleted = %v on the promised day", got.Deleted)
	}
}

func TestOneShortErrorDoesNotCostTheLastBackup(t *testing.T) {
	backups := &unmakeableBackups{outcome: backupStatusCompleted, triggerErr: errors.New("storage answered 503")}
	lab := newAccountLab(t, backups, 7*24*time.Hour)

	lab.waits()
	if said := requireStatus(t, lab.store, domain.StatusPausing).FailureReason; said != DeletionRetriesBackup {
		t.Fatalf("says %q", said)
	}
	backups.triggerErr = nil
	lab.age(16 * time.Minute)
	row := lab.scheduled()
	if row.PauseBackupID == noLastBackupMark || backups.triggers != 2 {
		t.Fatalf("backup %q after %d tries, want one made", row.PauseBackupID, backups.triggers)
	}
}

func TestAnAccountDeletionGoesOnAfterADayOfFailedBackups(t *testing.T) {
	backups := &unmakeableBackups{outcome: backupStatusFailed}
	lab := newAccountLab(t, backups, 7*24*time.Hour)

	lab.waits()
	lab.age(23 * time.Hour)
	lab.waits()
	lab.age(2 * time.Hour)
	row := lab.scheduled()

	if row.PauseBackupID != noLastBackupMark || row.DeletionDeleteBackups {
		t.Fatalf("mark %q deleteBackups %t, want no last backup and the others kept", row.PauseBackupID, row.DeletionDeleteBackups)
	}
	if !row.DeletionDueAt.Equal(lab.day) {
		t.Fatalf("due %s, want the promised day %s", row.DeletionDueAt, lab.day)
	}
	lab.goneOnTheDay()
}

func TestThePromisedDayWinsOverTheDayOfTries(t *testing.T) {
	lab := newAccountLab(t, &unmakeableBackups{outcome: backupStatusFailed}, 30*time.Minute)

	row := lab.scheduled()

	// No grace period is cut to make up for a day already that close.
	if row.DeletionDueAt.Before(time.Now().Add(DeletionGracePeriod - time.Hour)) {
		t.Fatalf("due %s", row.DeletionDueAt)
	}
}

func TestAnAccountDeletionWaitsForABackupStillRunning(t *testing.T) {
	backups := &unmakeableBackups{outcome: "running"}
	lab := newAccountLab(t, backups, 7*24*time.Hour)

	lab.waits()
	lab.age(25 * time.Hour)
	lab.waits()
	if said := requireStatus(t, lab.store, domain.StatusPausing).FailureReason; said != DeletionWaitsForBackup {
		t.Fatalf("says %q", said)
	}
	backups.outcome = backupStatusFailed
	lab.scheduled()
}

// A project an earlier delete left to the customer, and possibly stopped, goes with the account all the same.
func TestAProjectLeftToTheCustomerGoesWithTheirAccount(t *testing.T) {
	backups := &unmakeableBackups{outcome: backupStatusFailed}
	lab := newAccountLab(t, backups, 7*24*time.Hour)
	lab.pauses.SetAccountDeletions(leavingAccount{})
	pauser := lab.pauses.pausers[domain.ModeK8s].(*fakePauser)
	pauser.pauseErr, pauser.notStopped = errClusterCut, true
	purge, keep := true, false
	_, _ = lab.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{DeleteBackups: &purge})
	pauser.pauseErr = nil
	_, _ = lab.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{DeleteBackups: &keep})
	if row := requireStatus(t, lab.store, domain.StatusPausing); row.PauseReason != pauseReasonLeftToCustomer {
		t.Fatalf("not left to the customer: %q", row.PauseReason)
	}

	lab.pauses.SetAccountDeletions(leavingAccount{day: lab.day, pending: true})
	lab.waits()
	if row := requireStatus(t, lab.store, domain.StatusPausing); row.PauseReason != PauseReasonDeletion {
		t.Fatalf("left to a customer who is leaving: %q", row.PauseReason)
	}
	lab.age(25 * time.Hour)
	lab.scheduled()
	lab.goneOnTheDay()
}

// The tries grow further apart: a backup that fails for good is not started every pass of the sweep.
func TestAFailingBackupIsTriedAtMostEightTimes(t *testing.T) {
	backups := &unmakeableBackups{outcome: backupStatusFailed}
	lab := newAccountLab(t, backups, 7*24*time.Hour)
	lab.waits()
	lab.age(10 * time.Minute)
	lab.waits()
	if backups.triggers != 1 {
		t.Fatalf("tried %d times within 15 minutes", backups.triggers)
	}
	for passes := 0; lab.pass() != nil; passes++ {
		if passes > 100 {
			t.Fatal("never went on")
		}
		lab.age(15 * time.Minute)
	}
	requireStatus(t, lab.store, domain.StatusPendingDeletion)
	if backups.triggers < 6 || backups.triggers > 8 {
		t.Fatalf("tried %d times", backups.triggers)
	}
}
