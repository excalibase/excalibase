package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1271: the rebuilt database is open to applications while it is checked.
// Before a rollback removes it, it is closed and copied, by the same rule as
// any database a restore replaces: no copy, no replacement (EXC-1228).

// ErrNeverReady marks a replace whose new database was never seen ready: no
// application logged in to it.
var ErrNeverReady = errors.New("the new database never became ready")

// keepRebuilt closes and copies the database a failed restore built and names
// the copy, "" when there is nothing an application could have written to. The
// project's page names it before the database is touched again.
func (r *InPlaceRestore) keepRebuilt(ctx context.Context, cluster InPlaceCluster, inst *domain.DatabaseInstance, cause error) (string, error) {
	neverReady := errors.Is(cause, ErrNeverReady)
	now, err := databaseBefore(ctx, cluster, inst)
	switch {
	case err != nil && !neverReady:
		return "", err
	case err != nil || now.gone:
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
	ReportRestoreProgress(ctx, domain.RestoreStepSafetyBackup)
	id, err := cluster.TakeSafetyBackup(ctx, inst)
	if err != nil {
		return "", fmt.Errorf("copy the restored database: %w", err)
	}
	inst.FailureReason = withCheckedCopy(inst.FailureReason, id)
	// The copy exists and the answer names it: a page that cannot be written
	// does not keep the customer's data from being put back.
	if err := r.setStatus(inst.ProjectID, domain.StatusRestoring, domain.RestoreStepReplacing, inst.FailureReason); err != nil {
		log.Printf("in-place restore %s: name the copy of the restored database: %v", inst.ProjectID, err)
	}
	ReportRestoreProgress(ctx, domain.RestoreStepRollingBack)
	return id, nil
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
