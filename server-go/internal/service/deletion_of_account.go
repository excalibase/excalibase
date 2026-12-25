package service

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1260: what a deletion that belongs to an account deletion does when no last backup can be made. The
// customer has decided and nobody is left to ask: the backup is tried again on the following passes, and the
// deletion goes on without it once the tries have failed for a day, or the account's promised day is close.

const (
	// accountBackupTries is how long the last backup of a leaving account is tried, from the first try.
	accountBackupTries = 24 * time.Hour
	// accountDayLead is how long before the promised day the deletion stops waiting, so a pass can still make it.
	accountDayLead = time.Hour
)

// DeletionRetriesBackup is what a project of a leaving account says while its last backup is still tried.
const DeletionRetriesBackup = "The last backup of the database could not be made yet. It is tried again, and the deletion goes on."

var errDeletionRetriesBackup error = &automaticRetry{ErrPauseNotObserved, DeletionRetriesBackup}

// accountDeletions says by which day a project's account was promised to be gone, for one being deleted.
type accountDeletions interface {
	AccountDeletionDay(ctx context.Context, projectID string) (day time.Time, pending bool, err error)
}

// SetAccountDeletions tells the pause which deletions belong to an account deletion.
func (s *PauseService) SetAccountDeletions(accounts accountDeletions) { s.accounts = accounts }

// accountDeletionDay reports the promised day of a project whose account is being deleted.
func (s *PauseService) accountDeletionDay(projectID string) (time.Time, bool) {
	if s.accounts == nil {
		return time.Time{}, false
	}
	// The wait's own context may have ended.
	ctx, cancel := context.WithTimeout(context.Background(), abandonBackupTimeout)
	defer cancel()
	day, pending, err := s.accounts.AccountDeletionDay(ctx, projectID)
	if err != nil {
		log.Printf("pause %s: read whether the account is being deleted: %v", projectID, err)
		return time.Time{}, false
	}
	return day, pending
}

func (s *PauseService) accountIsLeaving(projectID string) bool {
	_, leaving := s.accountDeletionDay(projectID)
	return leaving
}

// goesWithItsAccount reports a failed last backup the account deletion no longer waits for. A backup still
// running is waited for.
func (s *PauseService) goesWithItsAccount(inst *domain.DatabaseInstance, cause error) bool {
	day, leaving := s.accountDeletionDay(inst.ProjectID)
	if !leaving {
		return false
	}
	now, first := time.Now(), inst.DeletionScheduledAt
	dayIsClose := !now.Before(day.Add(-accountDayLead))
	if !dayIsClose && (first == nil || now.Sub(*first) < accountBackupTries) {
		return false
	}
	if inst.PauseBackupID != "" {
		ctx, cancel := context.WithTimeout(context.Background(), abandonBackupTimeout)
		defer cancel()
		status, err := s.backups.BackupStatus(ctx, inst.ProjectID, inst.PauseBackupID)
		// One that cannot be read holds the deletion only while there is time.
		if (err == nil && status != backupStatusFailed) || (err != nil && !dayIsClose) {
			return false
		}
	}
	log.Printf("pause %s: no last backup, the account is being deleted; the existing backups are kept (first try %v, promised day %s): %v",
		inst.ProjectID, first, day.Format(time.RFC3339), cause)
	return true
}

// keptAccountRequest is when a recorded deletion of a leaving account was first asked for: a later pass must not
// start the day of tries again.
func (s *ProvisioningService) keptAccountRequest(inst *domain.DatabaseInstance) *time.Time {
	pauses, ok := s.deletionPauser.(*PauseService)
	if !ok || !deletionRecorded(inst) || !pauses.accountIsLeaving(inst.ProjectID) {
		return nil
	}
	return inst.DeletionScheduledAt
}

// dueByTheAccountsDay ends a project's grace period on the account's promised day when only the tries for its
// last backup would take it past. A longer difference is left alone: no grace period is cut short.
func (s *ProvisioningService) dueByTheAccountsDay(projectID string, now, due time.Time) time.Time {
	pauses, ok := s.deletionPauser.(*PauseService)
	if !ok {
		return due
	}
	day, leaving := pauses.accountDeletionDay(projectID)
	if leaving && day.After(now) && day.Before(due) && due.Sub(day) <= accountBackupTries+accountDayLead {
		return day.UTC()
	}
	return due
}
