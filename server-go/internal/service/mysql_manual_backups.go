package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// A manual MySQL backup is a Job from MOCO's CronJob, which that CronJob's
// history limit deletes after the next scheduled run. So each manual run is
// also recorded: IN_PROGRESS with the time it was asked for, then pinned to
// its run's time (COMPLETED) or to FAILED once its Job is seen finished.

// manualRunStartWindow bounds how long after being asked for a manual run
// whose Job was never seen finished can have started.
const manualRunStartWindow = time.Hour

func (a *MySQLBackupAdapter) recordManualRun(ctx context.Context, projectID, jobName string, asked time.Time) error {
	if a.records == nil {
		return errors.New("manual MySQL backups need the backup record store")
	}
	err := a.records.Save(ctx, &domain.BackupRecord{
		ID: jobName, ProjectID: projectID, Timestamp: asked.UTC().Format(time.RFC3339),
		Type: backupTypeManual, Status: backupStatusInProgress,
	})
	if err != nil {
		return fmt.Errorf("record the manual backup: %w", err)
	}
	return nil
}

// manualRuns maps each completed run started by hand to the id it is listed
// under: the id its trigger returned when it was recorded (EXC-650), else
// its own.
func (a *MySQLBackupAdapter) manualRuns(ctx context.Context, projectID string, completed []mysqlBackup, jobs []*unstructured.Unstructured) (map[string]string, error) {
	records, err := a.manualRecords(ctx, projectID)
	if err != nil {
		return nil, err
	}
	live := jobsByName(jobs)
	claims, err := a.claimManualRuns(ctx, records, live, completed)
	if err != nil {
		return nil, err
	}
	manual := map[string]string{}
	for id, run := range claims {
		manual[run.ID] = id
	}
	for _, name := range slices.Sorted(maps.Keys(live)) {
		job := live[name]
		if _, recorded := records[name]; recorded || !k8s.IsManualMySQLBackupJob(job) {
			continue
		}
		if state := k8s.MySQLBackupJobState(job); state.Phase == k8s.MySQLJobSucceeded {
			if run, ok := firstRunBetween(unclaimed(completed, manual), state.Started, state.Finished); ok {
				manual[run.ID] = run.ID
			}
		}
	}
	return manual, nil
}

func jobsByName(jobs []*unstructured.Unstructured) map[string]*unstructured.Unstructured {
	byName := map[string]*unstructured.Unstructured{}
	for _, job := range jobs {
		byName[job.GetName()] = job
	}
	return byName
}

// runClaims is which run each manual record holds.
type runClaims struct {
	byRecord map[string]mysqlBackup
	// taken maps a held run's id to its record.
	taken map[string]string
}

func (c runClaims) claim(recordID string, run mysqlBackup) {
	c.byRecord[recordID], c.taken[run.ID] = run, recordID
}

// claimManualRuns gives each manual record its own run, the same on every
// read (EXC-1310): pinned records keep theirs, then those whose Job is there
// to bound their run, then the rest take the runs left, each in the order
// they were asked for, which is the order of their names. A copy taken before
// a restore is seen by its Job, so no record without one can take its run. Of
// records pinned to one run, the later ones move to the next run left.
func (a *MySQLBackupAdapter) claimManualRuns(ctx context.Context, records map[string]domain.BackupRecord,
	live map[string]*unstructured.Unstructured, completed []mysqlBackup) (map[string]mysqlBackup, error) {
	claims := runClaims{byRecord: map[string]mysqlBackup{}, taken: map[string]string{}}
	doubled, open, err := claimPinned(claims, records, completed)
	if err != nil {
		return nil, err
	}
	claimOpen := func(seen bool) error {
		for _, record := range open {
			if job := live[record.ID]; (job != nil) == seen {
				if err := a.claimOpenRecord(ctx, claims, record, job, completed); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := claimOpen(true); err != nil {
		return nil, err
	}
	for _, record := range doubled {
		if err := a.claimNextRun(ctx, claims, record, completed); err != nil {
			return nil, err
		}
	}
	return claims.byRecord, claimOpen(false)
}

// claimPinned claims the runs records are pinned to, and returns the records
// whose run another one holds and those not pinned yet.
func claimPinned(claims runClaims, records map[string]domain.BackupRecord,
	completed []mysqlBackup) (doubled, open []domain.BackupRecord, err error) {
	for _, id := range slices.Sorted(maps.Keys(records)) {
		record := records[id]
		if record.Status != backupStatusCompleted {
			open = append(open, record)
			continue
		}
		run, ok, _, err := manualRunOf(record, nil, completed)
		if err != nil {
			return nil, nil, err
		}
		if _, held := claims.taken[run.ID]; ok && held {
			doubled = append(doubled, record)
		} else if ok {
			claims.claim(id, run)
		}
	}
	return doubled, open, nil
}

func (a *MySQLBackupAdapter) claimNextRun(ctx context.Context, claims runClaims, record domain.BackupRecord, completed []mysqlBackup) error {
	at, err := recordTime(record)
	if err != nil {
		return err
	}
	run, ok := firstRunBetween(unclaimed(completed, claims.taken), at, at.Add(manualRunStartWindow))
	if !ok {
		return nil
	}
	claims.claim(record.ID, run)
	return a.pin(ctx, record, backupStatusCompleted, run.At)
}

// claimOpenRecord claims a run for a record not pinned yet, and records what
// its Job came to.
func (a *MySQLBackupAdapter) claimOpenRecord(ctx context.Context, claims runClaims, record domain.BackupRecord,
	job *unstructured.Unstructured, completed []mysqlBackup) error {
	run, ok, outcome, err := manualRunOf(record, job, unclaimed(completed, claims.taken))
	if err != nil {
		return err
	}
	if ok {
		claims.claim(record.ID, run)
	}
	switch outcome {
	case backupStatusCompleted:
		return a.pin(ctx, record, outcome, run.At)
	case backupStatusFailed:
		at, err := recordTime(record)
		if err != nil {
			return err
		}
		return a.pin(ctx, record, outcome, at)
	}
	return nil
}

// unclaimed are the runs no record holds yet; taken is keyed by run id.
func unclaimed(completed []mysqlBackup, taken map[string]string) []mysqlBackup {
	return slices.DeleteFunc(slices.Clone(completed), func(run mysqlBackup) bool {
		_, held := taken[run.ID]
		return held
	})
}

// recordedRun is the run a record's id names: the one it claims, else, where
// every run it could mean is claimed, the one it would name alone.
func (a *MySQLBackupAdapter) recordedRun(ctx context.Context, inst *domain.DatabaseInstance, backupID string,
	records map[string]domain.BackupRecord, completed []mysqlBackup) (mysqlBackup, bool, error) {
	jobs, err := a.backupJobs(ctx, inst)
	if err != nil {
		return mysqlBackup{}, false, err
	}
	live := jobsByName(jobs)
	claims, err := a.claimManualRuns(ctx, records, live, completed)
	if err != nil {
		return mysqlBackup{}, false, err
	}
	if run, ok := claims[backupID]; ok {
		return run, true, nil
	}
	run, ok, _, err := manualRunOf(records[backupID], live[backupID], completed)
	return run, ok, err
}

// runIDOf is the run a backup id names: a run's own time, or the trigger id
// of a recorded manual run once that run is in the bucket. Any other id is
// returned as it is, for the caller to refuse.
func (a *MySQLBackupAdapter) runIDOf(ctx context.Context, inst *domain.DatabaseInstance, backupID string, completed []mysqlBackup) (string, error) {
	if _, err := time.Parse(k8s.MOCOBackupTimeFormat, backupID); err == nil {
		return backupID, nil
	}
	records, err := a.manualRecords(ctx, inst.ProjectID)
	if err != nil {
		return "", err
	}
	if _, ok := records[backupID]; !ok {
		return backupID, nil
	}
	run, found, err := a.recordedRun(ctx, inst, backupID, records, completed)
	if err != nil || !found {
		return backupID, err
	}
	return run.ID, nil
}

func (a *MySQLBackupAdapter) manualRecords(ctx context.Context, projectID string) (map[string]domain.BackupRecord, error) {
	byJob := map[string]domain.BackupRecord{}
	if a.records == nil {
		return byJob, nil
	}
	records, err := a.records.ListByProject(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("list the manual backups of %s: %w", projectID, err)
	}
	for _, record := range records {
		if record.ProjectID == projectID && record.Type == backupTypeManual {
			byJob[record.ID] = record
		}
	}
	return byJob, nil
}

// manualRunOf is the run among completed a manual record names, and the
// status to record once its Job is seen finished.
func manualRunOf(record domain.BackupRecord, job *unstructured.Unstructured, completed []mysqlBackup) (mysqlBackup, bool, string, error) {
	at, err := recordTime(record)
	if err != nil {
		return mysqlBackup{}, false, "", err
	}
	switch record.Status {
	case backupStatusFailed:
		return mysqlBackup{}, false, "", nil
	case backupStatusCompleted:
		run, ok := firstRunBetween(completed, at, at)
		return run, ok, "", nil
	}
	if job == nil {
		run, ok := firstRunBetween(completed, at, at.Add(manualRunStartWindow))
		return run, ok, "", nil
	}
	state := k8s.MySQLBackupJobState(job)
	switch state.Phase {
	case k8s.MySQLJobFailed:
		return mysqlBackup{}, false, backupStatusFailed, nil
	case k8s.MySQLJobSucceeded:
		if run, ok := firstRunBetween(completed, at, state.Finished); ok {
			return run, true, backupStatusCompleted, nil
		}
	}
	return mysqlBackup{}, false, "", nil
}

func recordTime(record domain.BackupRecord) (time.Time, error) {
	at, err := time.Parse(time.RFC3339, record.Timestamp)
	if err != nil {
		return time.Time{}, fmt.Errorf("manual backup record %s has no time: %w", record.ID, err)
	}
	return at, nil
}

func (a *MySQLBackupAdapter) pin(ctx context.Context, record domain.BackupRecord, status string, at time.Time) error {
	record.Status, record.Timestamp = status, at.UTC().Format(time.RFC3339)
	if err := a.records.Save(ctx, &record); err != nil {
		return fmt.Errorf("record the outcome of manual backup %s: %w", record.ID, err)
	}
	return nil
}

// firstRunBetween is the oldest completed run from..until, to the second as
// MOCO names runs; a zero until is no bound.
func firstRunBetween(completed []mysqlBackup, from, until time.Time) (mysqlBackup, bool) {
	from = from.UTC().Truncate(time.Second)
	for _, run := range completed {
		if run.At.Before(from) {
			continue
		}
		if !until.IsZero() && run.At.After(until) {
			return mysqlBackup{}, false
		}
		return run, true
	}
	return mysqlBackup{}, false
}

// dropManualRecordsThrough removes the records of manual runs retention
// deletes. A record asked for by the newest deleted run may hold a later one
// (EXC-1310), so those are first pinned to the runs they keep.
func (a *MySQLBackupAdapter) dropManualRecordsThrough(ctx context.Context, inst *domain.DatabaseInstance, backups, expired []mysqlBackup) error {
	if a.records == nil || len(expired) == 0 {
		return nil
	}
	through := expired[len(expired)-1].At
	records, err := a.manualRecords(ctx, inst.ProjectID)
	if err != nil {
		return err
	}
	jobs, err := a.backupJobs(ctx, inst)
	if err != nil {
		return err
	}
	claims, err := a.claimManualRuns(ctx, records, jobsByName(jobs), completedMySQLBackups(backups))
	if err != nil {
		return err
	}
	for id, run := range claims {
		if run.At.After(through) {
			if err := a.pin(ctx, records[id], backupStatusCompleted, run.At); err != nil {
				return err
			}
		}
	}
	if err := a.records.DeleteThrough(ctx, inst.ProjectID, through); err != nil {
		return fmt.Errorf("delete the records of expired backups of %s: %w", inst.ProjectID, err)
	}
	return nil
}
