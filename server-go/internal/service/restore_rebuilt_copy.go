package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1271: the rebuilt database is open to applications while it is checked.
// Before a rollback removes it, it is closed and copied, by the same rule as
// any database a restore replaces: no copy, no replacement (EXC-1228).

// ErrNeverReady marks a replace whose new database was never seen ready: no
// application logged in to it.
var ErrNeverReady = errors.New("the new database never became ready")

// errCaptureNotRestarted is a replaced database that passed its check but whose
// change capture did not start. It says nothing against the database.
var errCaptureNotRestarted = errors.New("change capture did not restart")

// keepRebuilt closes and copies the database a failed restore built and names
// the copy, "" when there is nothing an application could have written to. The
// project's page names it before the database is touched again.
func (r *InPlaceRestore) keepRebuilt(ctx context.Context, cluster InPlaceCluster, inst *domain.DatabaseInstance, cause error) (string, error) {
	// Proven never to have opened: nothing was written that a copy would keep. Anything less keeps the rules below.
	if errors.Is(cause, ErrNeverOpened) {
		return "", nil
	}
	neverReady := errors.Is(cause, ErrNeverReady)
	now, err := databaseBefore(ctx, cluster, inst)
	switch {
	case err != nil && !neverReady:
		return "", err
	case err != nil || now.nothingToKeep():
		return "", nil
	}
	if err := r.stillOurs(inst); err != nil {
		return "", err
	}
	stopCtx, cancel := context.WithTimeout(ctx, writeStopLimit)
	defer cancel()
	if err := cluster.StopWrites(stopCtx, inst); err != nil {
		if neverReady && errors.Is(err, ErrNothingClosed) {
			return "", nil
		}
		return "", fmt.Errorf("close the restored database: %w", err)
	}
	// Not SAFETY_BACKUP: the database has been replaced, and a job left there
	// by this copy would say it had not (EXC-1268).
	ReportRestoreProgress(ctx, domain.RestoreStepRollingBack)
	takenAt := time.Now().UTC()
	id, err := cluster.TakeSafetyBackup(ctx, inst)
	if err != nil {
		return "", fmt.Errorf("copy the restored database: %w", err)
	}
	// A record that cannot be written does not keep the customer's data from being put back.
	if err := r.recordRestoreCopy(inst, id, restoreCopyChecked, takenAt); err != nil {
		log.Printf(restoreLogLine, inst.ProjectID, err)
	}
	// Proven restorable like the first copy, before the database is removed.
	if _, err := cluster.InPlaceRecoveryTarget(ctx, inst, domain.RestoreRequest{BackupID: id}); err != nil {
		return "", fmt.Errorf("the copy of the restored database cannot be restored: %w", err)
	}
	inst.FailureReason = withCheckedCopy(inst.FailureReason, id)
	return id, r.nameCheckedCopy(inst)
}

// nameCheckedCopy puts the copy on the project's page, only while the row is
// still this run's: a copy takes long enough for a deletion or the recovery
// pass to have taken it.
func (r *InPlaceRestore) nameCheckedCopy(inst *domain.DatabaseInstance) error {
	row, err := r.projectRow(inst.ProjectID)
	if err == nil {
		row.FailureReason = inst.FailureReason
		err = r.instances.UpdateRestoreRun(row, domain.RestoreStepReplacing, inst.RollbackLog)
	}
	if errors.Is(err, storage.ErrProjectStatusChanged) {
		return errors.Join(errRunLost, err)
	}
	if err == nil {
		return nil
	}
	// The copy exists and the answer names it: a page that cannot be written
	// does not keep the customer's data from being put back.
	log.Printf("in-place restore %s: name the copy of the restored database: %v", inst.ProjectID, err)
	return r.stillOurs(inst)
}

// withCheckedCopy is reason naming the copy of the database that was removed.
func withCheckedCopy(reason, id string) string {
	if id == "" {
		return reason
	}
	return reason + fmt.Sprintf(RestoreCheckedCopyFormat, id)
}

// stopKept leaves stopped a project whose restored database stays, because it
// could not be copied: the copy from before the restore stays named beside it.
func (r *InPlaceRestore) stopKept(ctx context.Context, inst *domain.DatabaseInstance, safety *safetyBackup, cause error) error {
	log.Printf("ERROR: in-place restore %s: the restored database cannot be copied, it is kept: %v", inst.ProjectID, cause)
	if r.alerter != nil {
		r.alerter.DatabaseUncopiable(ctx, inst.ProjectID)
	}
	return r.stop(inst, fmt.Sprintf(RestoreKeptFormat, safety.id), cause)
}

// captureDown names the record, kept with the project's cleanup results, that
// says a restored project's change capture still has to be started.
const captureDown = "restore-capture-down"

// captureAlertAfter is how long the passes try before staff hear of it.
const captureAlertAfter = 5 * time.Minute

// downSince is when the capture was first recorded as down; zero if unreadable,
// which alerts at once.
func downSince(inst *domain.DatabaseInstance) time.Time {
	records := parseRollbackLog(inst.RollbackLog)
	at := slices.IndexFunc(records, isCaptureDown)
	if at < 0 {
		return time.Now()
	}
	since, _ := time.Parse(time.RFC3339, records[at].ForFailure)
	return since
}

func isCaptureDown(r provisioner.CleanupResult) bool { return r.Name == captureDown }

// finishedRepairingCapture closes a restore that replaced the database, and
// leaves a change capture that did not start to the recovery pass.
func (r *InPlaceRestore) finishedRepairingCapture(ctx context.Context, inst *domain.DatabaseInstance, safety *safetyBackup, captureErr error) error {
	if err := r.finished(ctx, inst, safety); err != nil || captureErr == nil {
		return err
	}
	log.Printf("ERROR: in-place restore %s: %v; it is tried again", inst.ProjectID, captureErr)
	row, err := r.projectRow(inst.ProjectID)
	if err == nil {
		row.RollbackLog, err = withCaptureDown(row.RollbackLog, true)
	}
	if err == nil {
		err = r.instances.UpdateIfStatus(row, row.Status)
	}
	if err != nil {
		log.Printf("ERROR: in-place restore %s: record the change capture to start: %v", inst.ProjectID, err)
	}
	return nil
}

// SetRestoreCaptureRestarter wires how the recovery pass starts change capture.
func (s *ProvisioningService) SetRestoreCaptureRestarter(restart func(context.Context, *domain.DatabaseInstance) error) {
	s.restartCapture = restart
}

func captureLeftDown(inst *domain.DatabaseInstance) bool {
	return inst.Status == string(domain.StatusActive) && slices.ContainsFunc(parseRollbackLog(inst.RollbackLog), isCaptureDown)
}

// repairCapture starts the change capture a restore could not, and reports
// whether it is still down.
func (s *ProvisioningService) repairCapture(ctx context.Context, projectID string) bool {
	release, claimed, err := s.claimer().Claim(ctx, projectID, OperationRestore)
	if err != nil || !claimed {
		if err != nil {
			log.Printf("restart change capture of %s: claim the project: %v", projectID, err)
		}
		// Another pod holds the project: its alert stays.
		return true
	}
	defer release()
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil {
		return true
	}
	if inst == nil || !captureLeftDown(inst) {
		return false
	}
	restart := s.restartCapture
	if restart == nil {
		restart = s.RestartReplication
	}
	if err := restart(ctx, inst); err != nil {
		log.Printf("ERROR: restart change capture of %s: %v", projectID, err)
		if time.Since(downSince(inst)) >= captureAlertAfter {
			s.restoreAlert(func(a RestoreAlerter) { a.CaptureDown(ctx, projectID) })
		}
		return true
	}
	if inst.RollbackLog, err = withCaptureDown(inst.RollbackLog, false); err == nil {
		err = s.store.UpdateIfStatus(inst, inst.Status)
	}
	if err != nil {
		log.Printf("ERROR: record the restarted change capture of %s: %v", projectID, err)
	}
	return false
}

// dropRestoreOrder rewrites a sentence that may tell to restore, which is now
// refused. The one of a database still closed stays: the recovery pass returns
// the project to service by it.
func (r *InPlaceRestore) dropRestoreOrder(inst *domain.DatabaseInstance) {
	if inst.FailureReason == RestoreWritesStillStopped {
		return
	}
	inst.FailureReason = copiesNamed(inst.FailureReason)
	if err := r.setStatus(inst.ProjectID, domain.StatusRestoring, inst.CurrentStep, inst.FailureReason); err != nil {
		log.Printf("in-place restore %s: record the refusal: %v", inst.ProjectID, err)
	}
}

// checkedCopyPattern finds the copy of a database a rollback removed.
var checkedCopyPattern = regexp.MustCompile(regexp.QuoteMeta(restoreCheckedCopyMark) + ` are in backup ([A-Za-z0-9._:-]+)`)

// copiesNamed is the sentence of a refused project: the copies reason names,
// the first and the newest, and nothing to do with them.
func copiesNamed(reason string) string {
	named := rowBackupPattern.FindAllStringSubmatch(reason, -1)
	if len(named) == 0 {
		return RestoreUncopied
	}
	first, newest := strings.TrimSuffix(named[0][1], "."), strings.TrimSuffix(named[len(named)-1][1], ".")
	said := fmt.Sprintf(RestoreHeldFormat, first)
	// The copy that holds what was saved during a check is never dropped.
	if checked := checkedCopyPattern.FindStringSubmatch(reason); checked != nil {
		said = withCheckedCopy(said, strings.TrimSuffix(checked[1], "."))
		if newest == strings.TrimSuffix(checked[1], ".") {
			newest = first
		}
	}
	if newest != first {
		said += fmt.Sprintf(RestoreAlsoCopiedFormat, newest)
	}
	return said
}
