package service

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1268: a restore copies the database before replacing it. Such a copy is restored only when it is
// named, and "latest backup" is one taken of the database that stands now.

// listBackupsFailed wraps a backup list that could not be read.
const listBackupsFailed = "list backups of %s: %w"

// restoreCopyName names the record, kept with the project's cleanup results, of one backup a restore took.
const restoreCopyName = "restore-copy"

// What a restore's copy holds, as the backup list says it.
const (
	restoreCopyBefore  = "BEFORE_RESTORE"
	restoreCopyChecked = "DURING_RESTORE_CHECK"
)

// restoreReplaced names the record of when a restore last replaced the database.
const restoreReplaced = "restore-replaced"

// restoreCopiesKept is far past what retention keeps of them.
const restoreCopiesKept = 50

type restoreCopyRecord struct {
	id, kind string
	takenAt  time.Time
}

func isRestoreCopy(r provisioner.CleanupResult) bool { return r.Name == restoreCopyName }

// restoreCopies are the copies the project's restores took, oldest first.
func restoreCopies(rollbackLog string) []restoreCopyRecord {
	var copies []restoreCopyRecord
	for _, record := range parseRollbackLog(rollbackLog) {
		if !isRestoreCopy(record) {
			continue
		}
		fields := strings.Fields(record.ForFailure)
		if len(fields) != 3 {
			continue
		}
		takenAt, _ := time.Parse(time.RFC3339, fields[2])
		copies = append(copies, restoreCopyRecord{id: fields[0], kind: fields[1], takenAt: takenAt})
	}
	return copies
}

// withRestoreCopy is rollbackLog with one more copy, the newest kept.
func withRestoreCopy(rollbackLog, backupID, kind string, takenAt time.Time) (string, error) {
	records := append(parseRollbackLog(rollbackLog), provisioner.CleanupResult{Name: restoreCopyName, OK: true,
		ForFailure: backupID + " " + kind + " " + takenAt.UTC().Format(time.RFC3339)})
	for spare := len(restoreCopies(rollbackLog)) + 1 - restoreCopiesKept; spare > 0; spare-- {
		at := slices.IndexFunc(records, isRestoreCopy)
		records = slices.Delete(records, at, at+1)
	}
	return encodeRecords(records)
}

// withReplaced is rollbackLog saying the database was replaced at at; only the last time is kept.
func withReplaced(rollbackLog string, at time.Time) (string, error) {
	records := slices.DeleteFunc(parseRollbackLog(rollbackLog), isReplacedRecord)
	return encodeRecords(append(records,
		provisioner.CleanupResult{Name: restoreReplaced, OK: true, ForFailure: at.UTC().Format(time.RFC3339)}))
}

func isReplacedRecord(r provisioner.CleanupResult) bool { return r.Name == restoreReplaced }

// sinceRestore is what restores did to the project's backups: which of them are their copies, and when the
// database was last replaced, zero where it never was.
func sinceRestore(rollbackLog string) (map[string]string, time.Time) {
	kinds := map[string]string{}
	for _, copied := range restoreCopies(rollbackLog) {
		kinds[copied.id] = copied.kind
	}
	var since time.Time
	records := parseRollbackLog(rollbackLog)
	if at := slices.IndexFunc(records, isReplacedRecord); at >= 0 {
		since, _ = time.Parse(time.RFC3339, records[at].ForFailure)
	}
	return kinds, since
}

// backupStart is when the backup began, and so which database it was taken of; zero where unreadable.
func backupStart(ref BackupRef) time.Time {
	at, _ := time.Parse(time.RFC3339, ref.StartedAt)
	return at
}

// newestLiveBackup is the newest completed backup of the database that stands now.
func newestLiveBackup(refs []BackupRef, rollbackLog string) (BackupRef, bool) {
	copies, since := sinceRestore(rollbackLog)
	return newestCompletedBackup(slices.DeleteFunc(slices.Clone(refs), func(ref BackupRef) bool {
		_, copied := copies[ref.ID]
		return copied || backupStart(ref).Before(since)
	}))
}

// recordRestoreCopy names a copy this run took with the project.
func (r *InPlaceRestore) recordRestoreCopy(inst *domain.DatabaseInstance, backupID, kind string, takenAt time.Time) error {
	return r.recordOnProject(inst, func(rollbackLog string) (string, error) {
		return withRestoreCopy(rollbackLog, backupID, kind, takenAt)
	})
}

// recordReplaced notes that the database the earlier backups were taken of is gone. A record that cannot be
// written does not end the restore.
func (r *InPlaceRestore) recordReplaced(inst *domain.DatabaseInstance, at time.Time) {
	add := func(rollbackLog string) (string, error) { return withReplaced(rollbackLog, at) }
	if err := r.retried(inst.ProjectID, func() error { return r.recordOnProject(inst, add) }); err != nil {
		log.Printf(restoreLogLine, inst.ProjectID, err)
	}
}

// recordOnProject adds to the project's records. inst is the run's own view of the row, kept in step so that
// its later writes still find the row theirs.
func (r *InPlaceRestore) recordOnProject(inst *domain.DatabaseInstance, add func(string) (string, error)) error {
	row, err := r.projectRow(inst.ProjectID)
	if err != nil {
		return err
	}
	// A write that landed with only its answer lost leaves the row as this one would.
	landed, err := add(inst.RollbackLog)
	if err != nil {
		return err
	}
	ours := row.RollbackLog == inst.RollbackLog || row.RollbackLog == landed
	if row.RollbackLog, err = add(row.RollbackLog); err != nil {
		return err
	}
	if err := r.instances.UpdateIfStatus(row, row.Status); err != nil {
		return fmt.Errorf("record the restore on the project: %w", err)
	}
	if ours {
		inst.RollbackLog = row.RollbackLog
	}
	return nil
}

// backUpSinceRestore takes a backup of a database a restore replaced and nothing has backed up since, so that
// "latest backup" names one again.
func backUpSinceRestore(ctx context.Context, adapter BackupAdapter, inst *domain.DatabaseInstance) error {
	copies, since := sinceRestore(inst.RollbackLog)
	if since.IsZero() {
		return nil
	}
	refs, err := adapter.List(ctx, inst)
	if err != nil {
		return fmt.Errorf(listBackupsFailed, inst.ProjectID, err)
	}
	covered := slices.ContainsFunc(refs, func(ref BackupRef) bool {
		_, copied := copies[ref.ID]
		return !copied && ref.Status != backupStatusFailed && !backupStart(ref).Before(since)
	})
	if covered {
		return nil
	}
	log.Printf("in-place restore %s: backing up the database as it is now", inst.ProjectID)
	_, err = adapter.TriggerManual(ctx, inst)
	return err
}

// BackupReplaced backs a restored Postgres up at once; it is tried until it starts.
func (a *K8sBackupAdapter) BackupReplaced(ctx context.Context, inst *domain.DatabaseInstance) error {
	return a.poller.WaitUntilReady(ctx, "backup of the restored database", func(ctx context.Context) (bool, error) {
		err := backUpSinceRestore(ctx, a, inst)
		if err != nil {
			log.Printf("in-place restore %s: %v; trying again", inst.ProjectID, err)
		}
		return err == nil, nil
	})
}
