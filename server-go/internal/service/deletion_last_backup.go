package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A deletion starts with a last backup. When one cannot be made the customer is told how old the newest one
// is and decides; deleting the backups too needs none (EXC-1260).

// What a project says when its deletion was given up because no last backup could be made. The one value is
// the time of the newest completed backup.
const (
	lastBackupFailedStart = "The project was not deleted: a last backup could not be made. "
	LastBackupOldFormat   = lastBackupFailedStart + "Your newest backup is from %s. " + lastBackupChoices
	lastBackupNone        = lastBackupFailedStart + "No completed backup of this database is listed. " + lastBackupChoices
	lastBackupUnknown     = lastBackupFailedStart + "We could not check when the newest backup was made. " + lastBackupChoices
	lastBackupChoices     = "To delete it anyway, delete again and choose to delete without a last backup, " +
		"which keeps the backups there are, or choose to delete the backups too."
	LastBackupTimeLayout = "2006-01-02 15:04 UTC"

	keptStart = "The backups are kept, but no last backup of this database was made when it was deleted. "
	keptEnd   = " To get everything back, cancel the deletion before it is due."
	// KeptOldFormat names the newest completed backup's time.
	KeptOldFormat = keptStart + "Your newest backup is from %s." + keptEnd
	keptNone      = keptStart + "No completed backup of this database is listed." + keptEnd
	keptUnknown   = keptStart + "We could not check when the newest backup was made." + keptEnd
)

// lastBackupStopped is for a deletion whose database an earlier try may already have stopped.
const lastBackupStopped = lastBackupFailedStart + "The database is stopped or stopping. Resume the project to " +
	"keep it, or delete again. " + lastBackupChoices

// LastBackupSentences are the fixed forms of those words.
func LastBackupSentences() []string {
	return []string{lastBackupNone, lastBackupUnknown, keptNone, keptUnknown, lastBackupStopped, pauseStoppedNoBackup}
}

// LastBackupError is a deletion given up because no last backup could be made; its text is the customer's.
type LastBackupError struct{ Text string }

func (e *LastBackupError) Error() string { return e.Text }
func (e *LastBackupError) Unwrap() error { return errDeletionDropped }

// completedBackups reads when the project's newest completed backup started, "" when it has none.
type completedBackups interface {
	NewestCompletedBackup(ctx context.Context, projectID string) (string, error)
}

// These stand on a project's row where its last backup would: the deletion made none. The chosen one is the
// customer's own choice to go without, kept on the row so a retry does not ask again.
const (
	noLastBackupMark   = "none"
	chosenNoLastBackup = "none-chosen"
)

// DeletionWaitsForBackup is what a project says while its deletion waits for a last backup that still runs.
const DeletionWaitsForBackup = "The last backup of the database is still running. The deletion goes on by itself " +
	"when it is done, and you can then cancel for 7 days. Resume the project to keep it."

var errDeletionWaitsForBackup error = &automaticRetry{ErrPauseNotObserved, DeletionWaitsForBackup}

func lacksLastBackup(mark string) bool { return mark == noLastBackupMark || mark == chosenNoLastBackup }

// recordLastBackupChoice writes the choice of this request over that of an earlier one.
func recordLastBackupChoice(inst *domain.DatabaseInstance, without bool) {
	if lacksLastBackup(inst.PauseBackupID) {
		inst.PauseBackupID = ""
	}
	if without {
		inst.PauseBackupID, inst.PauseBackupAt = chosenNoLastBackup, nil
	}
}

// lastBackupStillRuns reports a backup only the wait for which ran out, and counts its age from now, so the
// retry waits for this one however long it takes.
func (s *PauseService) lastBackupStillRuns(inst *domain.DatabaseInstance) bool {
	if inst.PauseBackupID == "" {
		return false
	}
	// The wait's own context has ended.
	ctx, cancel := context.WithTimeout(context.Background(), abandonBackupTimeout)
	defer cancel()
	status, err := s.backups.BackupStatus(ctx, inst.ProjectID, inst.PauseBackupID)
	if err != nil || status == backupStatusFailed || status == backupStatusCompleted {
		return false
	}
	inst.PauseBackupAt = &domain.FlexTime{Time: time.Now()}
	return true
}

// takeLastBackup is the backup a pause starts with. A deletion that takes the backups with it, or whose
// customer chose to go without, goes on when none can be made, and the row says that there is none.
func (s *PauseService) takeLastBackup(ctx context.Context, inst *domain.DatabaseInstance) error {
	deleting := inst.PauseReason == PauseReasonDeletion
	if deleting && inst.PauseBackupID == chosenNoLastBackup {
		return nil
	}
	err := s.awaitPrePauseBackup(ctx, inst)
	if err == nil || !deleting || errors.Is(err, storage.ErrProjectDeleting) {
		return err
	}
	if inst.DeletionDeleteBackups {
		log.Printf("pause %s: no last backup, and the deletion takes the backups: %v", inst.ProjectID, err)
	} else if !s.goesWithItsAccount(inst, err) {
		return err
	}
	inst.PauseBackupID, inst.PauseBackupAt = noLastBackupMark, nil
	return nil
}

func (s *PauseService) lastBackupFailure(ctx context.Context, projectID string) *LastBackupError {
	newest, known := s.newestBackupTime(ctx, projectID)
	switch {
	case !known:
		return &LastBackupError{Text: lastBackupUnknown}
	case newest == "":
		return &LastBackupError{Text: lastBackupNone}
	}
	return &LastBackupError{Text: fmt.Sprintf(LastBackupOldFormat, newest)}
}

// KeptWithoutLastBackup is what a customer reads who keeps the backups of a deletion that made no last one.
func (s *PauseService) KeptWithoutLastBackup(ctx context.Context, projectID string) string {
	newest, known := s.newestBackupTime(ctx, projectID)
	switch {
	case !known:
		return keptUnknown
	case newest == "":
		return keptNone
	}
	return fmt.Sprintf(KeptOldFormat, newest)
}

// newestBackupTime is the newest completed backup's time as a customer reads it, "" when there is none;
// known is false when it could not be read.
func (s *PauseService) newestBackupTime(ctx context.Context, projectID string) (newest string, known bool) {
	lister, ok := s.backups.(completedBackups)
	if !ok {
		return "", false
	}
	started, err := lister.NewestCompletedBackup(ctx, projectID)
	if err != nil {
		log.Printf("pause %s: read the newest backup: %v", projectID, err)
		return "", false
	}
	if started == "" {
		return "", true
	}
	at, err := time.Parse(time.RFC3339, started)
	if err != nil {
		log.Printf("pause %s: newest backup time %q: %v", projectID, started, err)
		return "", false
	}
	return at.UTC().Format(LastBackupTimeLayout), true
}

// lastBackupTeller words what keeping the backups means when a deletion made no last one (PauseService).
type lastBackupTeller interface {
	KeptWithoutLastBackup(ctx context.Context, projectID string) string
}

// sayWhetherALastBackupIsKept writes on a scheduled deletion, whose backup choice just changed, that
// keeping the backups keeps no last one.
func (s *ProvisioningService) sayWhetherALastBackupIsKept(ctx context.Context, inst *domain.DatabaseInstance) {
	if !lacksLastBackup(inst.PauseBackupID) {
		return
	}
	teller, ok := s.deletionPauser.(lastBackupTeller)
	inst.FailureReason = ""
	if ok && !inst.DeletionDeleteBackups {
		inst.FailureReason = teller.KeptWithoutLastBackup(ctx, inst.ProjectID)
	}
}

// pauseStoppedNoBackup is the same for a pause that is no deletion's.
const pauseStoppedNoBackup = "The pause did not complete and the database is stopped or stopping. Resume the " +
	"project to use it again."

// stopWasAsked reports a recorded step past the point where the database was asked to stop.
func stopWasAsked(step string) bool {
	return step == pauseStepStopWorkload || step == pauseStepWithdrawEndpoint || step == pauseStepRestoreReplication
}

// mayBeStopped reports a retried pause whose database cannot be called running: an earlier try asked it to
// stop, it is observed stopped, or nothing can say.
func (s *PauseService) mayBeStopped(pauser provisioner.Pauser, inst *domain.DatabaseInstance) bool {
	if stopWasAsked(inst.CurrentStep) {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), abandonBackupTimeout)
	defer cancel()
	stopped, err := pauser.WorkloadStopped(ctx, inst.Namespace, inst.ProjectID)
	if err != nil {
		log.Printf("pause %s: read whether the database is stopped: %v", inst.ProjectID, err)
	}
	return stopped || err != nil
}

// failStoppedWithoutBackup keeps the row PAUSING: the customer resumes, or deletes without a last backup.
func (s *PauseService) failStoppedWithoutBackup(inst *domain.DatabaseInstance, cause error) error {
	if errors.Is(cause, storage.ErrProjectDeleting) {
		return cause
	}
	var said error = &automaticRetry{ErrPauseNotObserved, pauseStoppedNoBackup}
	dropped := false
	if inst.PauseReason == PauseReasonDeletion {
		if s.lastBackupStillRuns(inst) {
			said = errDeletionWaitsForBackup
		} else {
			// The customer is told it was not deleted and decides: the request does not stay on record.
			said, dropped = &LastBackupError{Text: lastBackupStopped}, true
			forgetDeletionRequest(inst)
			inst.PauseReason = pauseReasonLeftToCustomer
		}
	}
	log.Printf("pause %s: no backup of a database that may be stopped: %v", inst.ProjectID, cause)
	inst.FailureReason = said.Error()
	if err := s.persistFrom(inst, string(domain.StatusPausing)); err != nil {
		return err
	}
	if dropped {
		s.tellDeletionDropped(context.Background(), inst.ProjectID)
	}
	return said
}

// pauseReasonLeftToCustomer stands on a project stopped part way by a deletion that was dropped: the
// platform does nothing more with it until the customer resumes it or deletes it again.
const pauseReasonLeftToCustomer = "left_to_customer"

// toldToResume reports a PAUSING project whose customer was told to resume it.
func toldToResume(inst *domain.DatabaseInstance) bool {
	return inst.PauseReason == pauseReasonLeftToCustomer || inst.FailureReason == pauseStoppedNoBackup
}

// recordStopAsked puts the step on a pausing row before the database is asked to stop, so a restart of the
// platform in the middle is recognised. A project stopped under another status keeps its own step.
func (s *PauseService) recordStopAsked(inst *domain.DatabaseInstance) error {
	if inst.Status != string(domain.StatusPausing) {
		return nil
	}
	inst.CurrentStep = pauseStepStopWorkload
	return s.persistFrom(inst, string(domain.StatusPausing))
}

// accountDeletions says whether a project goes because its owner's account is being deleted.
type accountDeletions interface {
	AccountBeingDeleted(ctx context.Context, projectID string) (bool, error)
}

// SetAccountDeletions lets a deletion that belongs to an account deletion go on without a last backup: the
// customer has decided, and nobody is left to ask.
func (s *PauseService) SetAccountDeletions(accounts accountDeletions) { s.accounts = accounts }

// goesWithItsAccount reports a failed last backup of a project whose account is being deleted. One still
// running, or whose state cannot be read, is waited for.
func (s *PauseService) goesWithItsAccount(inst *domain.DatabaseInstance, cause error) bool {
	if s.accounts == nil {
		return false
	}
	// The wait's own context may have ended.
	ctx, cancel := context.WithTimeout(context.Background(), abandonBackupTimeout)
	defer cancel()
	going, err := s.accounts.AccountBeingDeleted(ctx, inst.ProjectID)
	if err != nil {
		log.Printf("pause %s: read whether the account is being deleted: %v", inst.ProjectID, err)
	}
	if !going {
		return false
	}
	if inst.PauseBackupID != "" {
		if status, err := s.backups.BackupStatus(ctx, inst.ProjectID, inst.PauseBackupID); err != nil || status != backupStatusFailed {
			return false
		}
	}
	log.Printf("pause %s: no last backup, the account is being deleted; the existing backups are kept: %v", inst.ProjectID, cause)
	return true
}
