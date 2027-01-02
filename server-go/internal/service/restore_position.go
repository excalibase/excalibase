package service

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// A transaction id, an LSN and a restore point name are positions in one database's history, and do not say
// which. A restore in place starts another, where the same id and LSN come round again, so once a project has
// one they could land on a moment nobody asked for and are refused (EXC-1284).

const (
	positionAfterRebuild = "a transaction id, LSN or restore point name cannot be used on a project that was restored in place, " +
		"because it does not say which history it belongs to; choose a time, or a backup"
	positionNeedsBackup = "this project has several backups and nothing says which of them precedes that position; " +
		"name the backup taken before it together with it, or choose a time"
	positionNoBackup = "this project has no completed backup of the Postgres version it runs now; " +
		"choose a time, or an earlier backup"
	positionBackupTooNew = "no backup that could be used was taken before that position, and a later one cannot " +
		"be replayed back to it; choose a time, or an earlier backup"
	positionBackupUnplaced = "a backup of this project does not record where it ended, so nothing shows that one precedes " +
		"that position; name the backup taken before it together with it, or choose a time"
)

func byPosition(req domain.RestoreRequest) bool {
	return req.TargetXID != "" || req.TargetLSN != "" || req.TargetName != ""
}

// resolveForRequest is the base backup of a restore as it was asked for.
func (a *DockerBackupAdapter) resolveForRequest(ctx context.Context, source *domain.DatabaseInstance, req domain.RestoreRequest) (*domain.BackupRecord, error) {
	if byPosition(req) {
		return a.positionBase(ctx, source, req)
	}
	return a.resolveSourceBackup(ctx, source, req)
}

// positionBase is the backup a position is replayed from: the named one, the only one, or for an LSN the last
// that started in an earlier segment. Anything else is a guess and is refused.
func (a *DockerBackupAdapter) positionBase(ctx context.Context, source *domain.DatabaseInstance, req domain.RestoreRequest) (*domain.BackupRecord, error) {
	replaced, err := a.replacements(ctx, source.ProjectID)
	if err != nil {
		return nil, err
	}
	if len(replaced) > 0 {
		return nil, &RestoreTargetError{Message: positionAfterRebuild}
	}
	if req.BackupID != "" {
		named, err := a.resolveSourceBackup(ctx, source, req)
		if err == nil && a.allStartAfter(ctx, source.ProjectID, []domain.BackupRecord{*named}, req.TargetLSN) {
			return nil, &RestoreTargetError{Message: positionBackupTooNew}
		}
		return named, err
	}
	records, err := a.majorRecords(ctx, source)
	if err != nil {
		return nil, err
	}
	completed := slices.DeleteFunc(records, func(r domain.BackupRecord) bool { return r.Status != backupStatusCompleted })
	if len(completed) == 0 {
		return nil, &RestoreTargetError{Message: positionNoBackup}
	}
	if a.allStartAfter(ctx, source.ProjectID, completed, req.TargetLSN) {
		return nil, &RestoreTargetError{Message: positionBackupTooNew}
	}
	if len(completed) == 1 {
		return pickLatestCompletedBackup(completed)
	}
	if req.TargetLSN != "" {
		if base := a.lastBackupBeforeLSN(ctx, source.ProjectID, completed, req.TargetLSN); base != nil {
			return base, nil
		}
	}
	return nil, &RestoreTargetError{Message: positionNeedsBackup}
}

// lastBackupBeforeLSN is the newest backup whose first segment is earlier than the LSN's; nil where the notes
// of the backups' segments name none.
func (a *DockerBackupAdapter) lastBackupBeforeLSN(ctx context.Context, projectID string, records []domain.BackupRecord, lsn string) *domain.BackupRecord {
	wanted, ok := lsnSegment(lsn)
	if !ok {
		return nil
	}
	var chosen *domain.BackupRecord
	var chosenAt time.Time
	for i := range records {
		at, err := time.Parse(time.RFC3339, records[i].Timestamp)
		if err != nil || (chosen != nil && !at.After(chosenAt)) {
			continue
		}
		if first, known := a.firstSegment(ctx, projectID, records[i].ID); known && first < wanted {
			chosen, chosenAt = &records[i], at
		}
	}
	return chosen
}

// allStartAfter reports that every one of records is known to have started in a later segment than the LSN's,
// so none can be replayed to it. In the LSN's own segment, or with no note, the recovery decides.
func (a *DockerBackupAdapter) allStartAfter(ctx context.Context, projectID string, records []domain.BackupRecord, lsn string) bool {
	wanted, ok := lsnSegment(lsn)
	for _, record := range records {
		first, known := a.firstSegment(ctx, projectID, record.ID)
		ok = ok && known && first > wanted
	}
	return ok
}

// firstSegment is the count for the segment a backup started in, where its note names one.
func (a *DockerBackupAdapter) firstSegment(ctx context.Context, projectID, backupID string) (uint64, bool) {
	body, err := a.uploader.Download(ctx, a.bucket, a.startSegmentKey(projectID, backupID))
	if err != nil {
		return 0, false
	}
	note, err := readSmall(body)
	if err != nil {
		return 0, false
	}
	return noteSegment(note)
}

// segmentsPerLog is how many WAL segments of the default 16 MB make one LSN log.
const segmentsPerLog = 256

// lsnSegment counts the segments before the one an LSN such as 0/16B3748 lies in.
func lsnSegment(lsn string) (uint64, bool) {
	high, low, found := strings.Cut(lsn, "/")
	log, errHigh := strconv.ParseUint(high, 16, 32)
	offset, errLow := strconv.ParseUint(low, 16, 32)
	return log*segmentsPerLog + offset>>24, found && errHigh == nil && errLow == nil
}

// noteSegment is the same count for a segment's file name.
func noteSegment(name string) (uint64, bool) {
	if !walSegment.MatchString(name) {
		return 0, false
	}
	log, errLog := strconv.ParseUint(name[8:16], 16, 32)
	segment, errSegment := strconv.ParseUint(name[16:24], 16, 32)
	return log*segmentsPerLog + segment, errLog == nil && errSegment == nil
}

var _ RestoreTargetChecker = (*K8sBackupAdapter)(nil)

// futureTargetMargin is how far ahead of this server's clock a time is refused at once. A nearer one may have
// come by the time the job asks the database's own clock, which decides it then.
const futureTargetMargin = time.Minute

const targetTimeInFuture = "that time has not come yet; choose an earlier time, or a backup"

// CheckRestoreTarget refuses, before a restore is filed, a time still to come or after the database was stopped,
// a backup the project does not have, a position on a project restored in place and one that does not say which backup it follows.
func (a *K8sBackupAdapter) CheckRestoreTarget(ctx context.Context, inst *domain.DatabaseInstance, req domain.RestoreRequest) error {
	if req.TargetTime != nil && !req.TargetTime.Before(a.clock().Add(futureTargetMargin)) {
		return &RestoreTargetError{Message: targetTimeInFuture}
	}
	if err := a.refusePastTheStop(ctx, inst, req); err != nil {
		return err
	}
	if err := a.refusePositionAfterRebuild(ctx, inst.ProjectID, req); err != nil {
		return err
	}
	if err := a.refuseUnknownBackup(ctx, inst, req.BackupID); err != nil {
		return err
	}
	_, err := a.positionRequest(ctx, inst, req)
	return err
}

// positionRequest is req with the backup a transaction id or a restore point name is replayed from.
// CloudNativePG takes neither without one (its webhook's validateRecoveryTarget), and would say so only once
// the database being replaced is gone: the only completed backup is named for it, several are not guessed
// among. An LSN it places by itself, unless no backup it could use ended by then.
func (a *K8sBackupAdapter) positionRequest(ctx context.Context, src *domain.DatabaseInstance, req domain.RestoreRequest) (domain.RestoreRequest, error) {
	if err := a.refusePositionAfterRebuild(ctx, src.ProjectID, req); err != nil {
		return req, err
	}
	if req.TargetLSN != "" {
		return req, a.refuseLSNBeforeEveryBackup(ctx, src, req)
	}
	if req.BackupID != "" || (req.TargetXID == "" && req.TargetName == "") {
		return req, nil
	}
	completed, err := a.completedOnMajor(ctx, src)
	if err != nil {
		return req, err
	}
	switch len(completed) {
	case 0:
		return req, &RestoreTargetError{Message: positionNoBackup}
	case 1:
		req.BackupID = completed[0].ID
		return req, nil
	}
	return req, &RestoreTargetError{Message: positionNeedsBackup}
}

func (a *K8sBackupAdapter) refusePositionAfterRebuild(ctx context.Context, projectID string, req domain.RestoreRequest) error {
	if !byPosition(req) || a.restoreHistory == nil {
		return nil
	}
	jobs, err := a.restoreHistory.ListInPlaceRestoreJobs(ctx, projectID)
	if err != nil {
		return fmt.Errorf("read the project's earlier restores: %w", err)
	}
	for _, job := range jobs {
		if job.Status == domain.RestoreStatusCompleted || replacedTheDatabase(job) {
			return &RestoreTargetError{Message: positionAfterRebuild}
		}
	}
	return nil
}

// completedOnMajor is the completed backups the database that runs now can be replayed from: not those a major
// upgrade left behind.
func (a *K8sBackupAdapter) completedOnMajor(ctx context.Context, src *domain.DatabaseInstance) ([]BackupRef, error) {
	listed, err := a.List(ctx, src)
	if err != nil {
		return nil, err
	}
	var kept []BackupRef
	for _, backup := range listed {
		if backup.Status != backupStatusCompleted {
			continue
		}
		major, err := a.BackupMajor(ctx, src, backup.ID)
		if err != nil {
			return nil, err
		}
		if major == src.PostgresVersion {
			kept = append(kept, backup)
		}
	}
	return kept, nil
}

// refuseLSNBeforeEveryBackup refuses an LSN that no completed backup of the running major is known to have ended
// before: CloudNativePG starts from none that did not (barman-cloud, findClosestBackupFromTargetLSN), and would
// say so only once the database being replaced is gone. A named backup is refused only where it ended after it.
// Timelines are not compared: with no targetTLI the operator takes a backup of any.
func (a *K8sBackupAdapter) refuseLSNBeforeEveryBackup(ctx context.Context, src *domain.DatabaseInstance, req domain.RestoreRequest) error {
	wanted, err := parseLSN(req.TargetLSN)
	if err != nil {
		return nil
	}
	if req.BackupID != "" {
		end, known, err := a.backupEndLSN(ctx, src, req.BackupID)
		if err != nil || !known || end <= wanted {
			return err
		}
		return &RestoreTargetError{Message: positionBackupTooNew}
	}
	completed, err := a.completedOnMajor(ctx, src)
	if err != nil {
		return err
	}
	if len(completed) == 0 {
		return &RestoreTargetError{Message: positionNoBackup}
	}
	refusal := positionBackupTooNew
	for _, backup := range completed {
		end, known, err := a.backupEndLSN(ctx, src, backup.ID)
		if err != nil || (known && end < wanted) {
			return err
		}
		if !known {
			refusal = positionBackupUnplaced
		}
	}
	return &RestoreTargetError{Message: refusal}
}

// backupEndLSN is where a Backup says it ended; known is false where it does not say.
func (a *K8sBackupAdapter) backupEndLSN(ctx context.Context, src *domain.DatabaseInstance, name string) (end uint64, known bool, err error) {
	obj, err := a.k8sClient.GetCRD(ctx, k8s.CNPGBackupGVR, src.Namespace, name)
	if err != nil {
		return 0, false, fmt.Errorf("%w: %s: %w", ErrRestoreBackupUnusable, name, err)
	}
	text, _, _ := unstructured.NestedString(obj.Object, cnpgStatusField, "endLSN")
	end, parseErr := parseLSN(text)
	return end, parseErr == nil, nil
}

// refuseUnknownBackup refuses a named backup that is not a completed one of this project (EXC-1284). One
// that belongs to another project is not listed here, so it is answered like one that does not exist. A
// project with backups off is refused further on, in its own words.
func (a *K8sBackupAdapter) refuseUnknownBackup(ctx context.Context, inst *domain.DatabaseInstance, id string) error {
	if id == "" || !backupsOn(inst) {
		return nil
	}
	listed, err := a.List(ctx, inst)
	if err != nil {
		return err
	}
	for _, backup := range listed {
		if backup.ID == id && backup.Status == backupStatusCompleted {
			return nil
		}
	}
	return unknownBackup(id)
}

func unknownBackup(id string) error {
	return &RestoreTargetError{Message: fmt.Sprintf("backup %s is not one of this project's completed backups", id)}
}
