package service

import (
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1286: a stopped project's database may hold rows newer than the backup
// its page names. A restore copies it before replacing it, and the name of
// that copy stays with the project after the restore succeeded.

// RestoreLaterRowsReason ends the sentence of a restore that stopped answering.
// It holds because a database that cannot be copied is never replaced.
const RestoreLaterRowsReason = ". Rows written after that backup are not in it; before another restore replaces the database, we save what is in it as a backup and name it here"

// savedCopy names the record, kept with the project's cleanup results, of one
// such backup.
const savedCopy = "restore-saved-copy"

const savedCopiesKept = 5

// withLaterRows is an interrupted restore's sentence once it says what happens
// to newer rows. One that names no backup is left as it is.
func withLaterRows(reason string) string {
	if firstNamedBackup(reason) == "" || strings.Contains(reason, RestoreLaterRowsReason) {
		return reason
	}
	return reason + RestoreLaterRowsReason
}

func isSavedCopy(r provisioner.CleanupResult) bool { return r.Name == savedCopy }

// withSavedCopy is rollbackLog with one more saved backup, the newest kept.
func withSavedCopy(rollbackLog, backupID, writtenUntil string) (string, error) {
	records := append(parseRollbackLog(rollbackLog),
		provisioner.CleanupResult{Name: savedCopy, OK: true, ForFailure: backupID + " " + writtenUntil})
	for spare := len(SavedCopiesOf(records)) - savedCopiesKept; spare > 0; spare-- {
		at := slices.IndexFunc(records, isSavedCopy)
		records = slices.Delete(records, at, at+1)
	}
	return encodeRecords(records)
}

// SavedCopies are the backups the project's restores took of a stopped
// project's database, oldest first.
func SavedCopies(rollbackLog string) []domain.SavedCopy {
	return SavedCopiesOf(parseRollbackLog(rollbackLog))
}

// SavedCopiesOf is SavedCopies of records already read.
func SavedCopiesOf(records []provisioner.CleanupResult) []domain.SavedCopy {
	var copies []domain.SavedCopy
	for _, record := range records {
		if !isSavedCopy(record) {
			continue
		}
		id, until, _ := strings.Cut(record.ForFailure, " ")
		copies = append(copies, domain.SavedCopy{BackupID: id, WrittenUntil: until})
	}
	return copies
}

// holding is the project's sentence once the copy of this try exists: the
// first good copy, and at most this newer one beside it.
func holding(inst *domain.DatabaseInstance, copied string) string {
	if inst.Status == string(domain.StatusActive) {
		return fmt.Sprintf(RestoreHeldFormat, copied)
	}
	before, earlier, _ := strings.Cut(inst.FailureReason, restoreAlsoCopiedMark)
	if first := firstNamedBackup(earlier); first != "" && firstNamedBackup(before) == "" {
		before = fmt.Sprintf(RestoreHeldFormat, first)
	}
	kept := RestoreStoppedReason
	if firstNamedBackup(before) != "" {
		kept = copiesNamed(before)
	}
	return kept + fmt.Sprintf(RestoreAlsoCopiedFormat, copied)
}

// heldUncopied is that sentence where there is nothing left to copy. Either one is written as the database is about to
// be removed, so of an earlier restore it keeps the names of the copies and nothing it said of the database.
func heldUncopied(inst *domain.DatabaseInstance) string {
	way := namedWayBack(inst)
	if way == "" {
		return ""
	}
	return copiesNamed(way)
}

// keepCopyName names with the project a copy taken by a restore that then
// replaced nothing. The copy is in the backup list whether this lands or not.
func (r *InPlaceRestore) keepCopyName(projectID string, kept *safetyBackup) {
	row, err := r.projectRow(projectID)
	if err == nil {
		row.RollbackLog, err = withSavedCopy(row.RollbackLog, kept.id, kept.takenAt.Format(time.RFC3339))
	}
	if err == nil {
		err = r.instances.UpdateIfStatus(row, row.Status)
	}
	if err != nil {
		log.Printf("in-place restore %s: name the saved copy %s: %v", projectID, kept.id, err)
	}
}

// stoppedToReplacing is toReplacing of a project that was not running. One
// with a copy was closed for it, and goes on only while that record stands:
// a recovery pass that opened the database took it away.
func (r *InPlaceRestore) stoppedToReplacing(inst *domain.DatabaseInstance, reason string, kept *safetyBackup) error {
	row, err := r.projectRow(inst.ProjectID)
	if err != nil {
		return err
	}
	row.Status, row.CurrentStep, row.FailureReason = string(domain.StatusRestoring), domain.RestoreStepReplacing, reason
	if kept == nil {
		ours := row.RollbackLog == inst.RollbackLog
		if row.RollbackLog, err = withNothingOpened(row.RollbackLog); err != nil {
			return err
		}
		if err = r.instances.Update(row); err == nil && ours {
			inst.RollbackLog = row.RollbackLog
		}
		return r.recorded(inst.ProjectID, domain.StatusRestoring, err)
	}
	closedWith := inst.RollbackLog
	saved, err := withSavedCopy(closedWith, kept.id, kept.takenAt.Format(time.RFC3339))
	if err != nil {
		return err
	}
	if row.RollbackLog, err = withNothingOpened(saved); err != nil {
		return err
	}
	err = r.instances.UpdateRestoreRun(row, domain.RestoreStepRestoreStopped, closedWith)
	if errors.Is(err, storage.ErrProjectStatusChanged) {
		return errors.Join(errRunLost, err)
	}
	if err == nil {
		inst.RollbackLog = row.RollbackLog
	}
	return r.recorded(inst.ProjectID, domain.StatusRestoring, err)
}
