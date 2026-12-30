package service

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1395: a server can die after it opened a restored database and before it wrote how the restore ended. The
// sweep and the recovery pass read that from the project, and never send its customer to restore over what was
// written since.

// What is said where the server stopped while the database was being opened and nothing has proved it yet.
const (
	RestoreOpeningUnknownReason = "the platform stopped while it was opening your database after a restore, so it may already be in use. " +
		"Do not restore again: that would remove what was written since. If the project does not start, tell us"
	RestoreOpeningUnknownFormat = RestoreOpeningUnknownReason + ". The data from just before this restore is in backup %s"
)

const (
	// restoreRanReason is for a job whose database the project has run on, where nothing tells which one it was.
	restoreRanReason = "the platform stopped during this restore, and the database has been in use since. " +
		"Do not restore again before you have checked your data"
	// restorePutBackRunningReason begins as every put back does: restores to a time read that.
	restorePutBackRunningReason = restorePutBackStart + " as it was before the restore, and in use; nothing needs to be started again"
)

// openedBy names the record of which job last went on to open the database, and whether it opened the copy put
// back. The replace takes it away, so a row at the replacing step carries only what that run did. Unlike the
// opening record it stays once the project runs.
const openedBy = "restore-opened-by"

const (
	// nothingOpened is the record of a replace that has opened nothing, over an opening an earlier restore left.
	nothingOpened = "-"
	putBackMark   = " put-back"
)

func isOpenedByRecord(r provisioner.CleanupResult) bool { return r.Name == openedBy }

// openedByRecord is what the record holds, and whether there is one.
func openedByRecord(rollbackLog string) (string, bool) {
	records := parseRollbackLog(rollbackLog)
	at := slices.IndexFunc(records, isOpenedByRecord)
	if at < 0 {
		return "", false
	}
	return records[at].ForFailure, true
}

func withOpenedRecord(rollbackLog, value string) (string, error) {
	records := slices.DeleteFunc(parseRollbackLog(rollbackLog), isOpenedByRecord)
	if value != "" {
		records = append(records, provisioner.CleanupResult{Name: openedBy, OK: true, ForFailure: value})
	}
	return encodeRecords(records)
}

// recordOpenedBy records that the run's job goes on to open the database.
func (r *InPlaceRestore) recordOpenedBy(ctx context.Context, inst *domain.DatabaseInstance, putBack bool) error {
	value := restoreJobOf(ctx)
	if putBack {
		value += putBackMark
	}
	change := func(rollbackLog string) (string, error) { return withOpenedRecord(rollbackLog, value) }
	return r.retried(inst.ProjectID, func() error { return r.recordOnProject(inst, change) })
}

// withNothingOpened is rollbackLog of a database about to be replaced: what an earlier replace opened says
// nothing of the one to come.
func withNothingOpened(rollbackLog string) (string, error) {
	value := ""
	if _, opening := openingJob(rollbackLog); opening {
		value = nothingOpened
	}
	return withOpenedRecord(rollbackLog, value)
}

// forgetOpened does that before the copy is put back, on a row that is at the replacing step already.
func (r *InPlaceRestore) forgetOpened(inst *domain.DatabaseInstance) {
	if _, recorded := openedByRecord(inst.RollbackLog); !recorded && !openingRecorded(inst) {
		return
	}
	// The copy is put back whether or not this can be written.
	err := r.retried(inst.ProjectID, func() error { return r.recordOnProject(inst, withNothingOpened) })
	if err != nil {
		log.Printf(restoreLogLine, inst.ProjectID, err)
	}
}

func openedByPutBack(inst *domain.DatabaseInstance) bool {
	value, _ := openedByRecord(inst.RollbackLog)
	return strings.HasSuffix(value, putBackMark)
}

// openingMayHaveHappened says the replace at hand went on to open its database. A row an older server left has
// only the opening record.
func openingMayHaveHappened(inst *domain.DatabaseInstance) bool {
	if value, recorded := openedByRecord(inst.RollbackLog); recorded {
		return value != nothingOpened
	}
	return openingRecorded(inst)
}

// newestNamedCopy is the backup the project's sentence names that holds the data from just before the latest
// restore: a sentence may name an earlier one's copy before it.
func newestNamedCopy(inst *domain.DatabaseInstance) string {
	named := map[string]bool{}
	for _, match := range rowBackupPattern.FindAllStringSubmatch(inst.FailureReason, -1) {
		named[strings.TrimSuffix(match[1], ".")] = true
	}
	for _, copied := range slices.Backward(restoreCopies(inst.RollbackLog)) {
		if copied.kind == restoreCopyBefore && named[copied.id] {
			return copied.id
		}
	}
	return firstNamedBackup(inst.FailureReason)
}

// namingCopies is reason, naming the first copy, which holds the data from before restores that did not succeed,
// and beside it the newest one, as holding does.
func namingCopies(first, newest, reason, format string) string {
	if first == "" {
		first = newest
	}
	if first == "" {
		return reason
	}
	said := fmt.Sprintf(format, first)
	if newest != "" && newest != first {
		said += fmt.Sprintf(RestoreAlsoCopiedFormat, newest)
	}
	return said
}

// interruptedOpeningReason is the project's sentence once its server stopped while opening.
func interruptedOpeningReason(inst *domain.DatabaseInstance) string {
	return namingCopies(firstNamedBackup(inst.FailureReason), newestNamedCopy(inst), RestoreOpeningUnknownReason, RestoreOpeningUnknownFormat)
}

// shutAfterAllReason replaces that sentence where the database turns out never to have opened.
func shutAfterAllReason(inst *domain.DatabaseInstance) string {
	if openedByPutBack(inst) {
		return namingCopies("", newestNamedCopy(inst), RestoreNotOpenedReason, RestorePutBackNotOpenedFormat)
	}
	return namingCopies(firstNamedBackup(inst.FailureReason), newestNamedCopy(inst), RestoreNotOpenedReason, RestoreNotOpenedFormat)
}

// passWrote says reason is what the sweep or the recovery pass put on the row of a run that is still alive.
func passWrote(reason string, run *domain.DatabaseInstance) bool {
	return reason == withLaterRows(run.FailureReason) || reason == interruptedOpeningReason(run) ||
		reason == shutAfterAllReason(run)
}

// The starts of the sentences a run stops an opened project with, those of older servers among them.
const (
	openedSentenceStart  = "the restore put your data in place, but we could not"
	putBackSentenceStart = "the restore did not complete. We put your data from before it back, but we could not"
)

// abandonedOutcome is how an in-place job whose server stopped ended, as far as its project tells. row is nil
// where the project is gone.
func abandonedOutcome(jobID string, row *domain.DatabaseInstance) (status, reason string) {
	if row == nil {
		return domain.RestoreStatusFailed, abandonedRestoreReason
	}
	value, recorded := openedByRecord(row.RollbackLog)
	job, putBack := strings.CutSuffix(value, putBackMark)
	mine := recorded && job == jobID
	_, ran := finishedRestores(row.RollbackLog)[jobID]
	// What the project ran on for this job, where that was recorded: it stays through later restores.
	switch finishedAs(row.RollbackLog, jobID) {
	case finishedRestored:
		return domain.RestoreStatusCompleted, ""
	case finishedPutBack:
		return domain.RestoreStatusFailed, restorePutBackRunningReason
	}
	if !recorded {
		// An older server's record; a MySQL one names no job.
		by, opening := openingJob(row.RollbackLog)
		mine = opening && (by == jobID || by == "")
	}
	switch {
	case mine && recorded && (ran || domain.IsActive(row.Status)) && putBack:
		return domain.RestoreStatusFailed, restorePutBackRunningReason
	case mine && recorded && (ran || domain.IsActive(row.Status)):
		return domain.RestoreStatusCompleted, ""
	case ran:
		return domain.RestoreStatusFailed, restoreRanReason
	case !mine:
		return domain.RestoreStatusFailed, abandonedRestoreReason
	case row.CurrentStep == domain.RestoreStepRestoreStopped &&
		(strings.HasPrefix(row.FailureReason, openedSentenceStart) || strings.HasPrefix(row.FailureReason, putBackSentenceStart)):
		return domain.RestoreStatusFailed, row.FailureReason
	}
	return domain.RestoreStatusFailed, RestoreOpeningUnknownReason
}

// sweepWrote says the sweep, not the run, gave the job its words: the run may still have been promoting.
func sweepWrote(reason string) bool {
	switch reason {
	case abandonedRestoreReason, RestoreOpeningUnknownReason, restoreRanReason, restorePutBackRunningReason:
		return true
	}
	return false
}
