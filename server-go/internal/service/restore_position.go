package service

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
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
		"take a backup first, or choose a time, or an earlier backup"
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
		return a.resolveSourceBackup(ctx, source, req)
	}
	records, err := a.majorRecords(ctx, source)
	if err != nil {
		return nil, err
	}
	completed := slices.DeleteFunc(records, func(r domain.BackupRecord) bool { return r.Status != backupStatusCompleted })
	if len(completed) == 0 {
		return nil, &RestoreTargetError{Message: positionNoBackup}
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
		body, err := a.uploader.Download(ctx, a.bucket, a.startSegmentKey(projectID, records[i].ID))
		if err != nil {
			continue
		}
		note, err := readSmall(body)
		if first, known := noteSegment(note); err == nil && known && first < wanted {
			chosen, chosenAt = &records[i], at
		}
	}
	return chosen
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

// CheckRestoreTarget refuses, before a restore is filed, a position on a project restored in place and one
// that does not say which backup it follows.
func (a *K8sBackupAdapter) CheckRestoreTarget(ctx context.Context, inst *domain.DatabaseInstance, req domain.RestoreRequest) error {
	_, err := a.positionRequest(ctx, inst, req)
	return err
}

// positionRequest is req with the backup a transaction id or a restore point name is replayed from.
// CloudNativePG takes neither without one (its webhook's validateRecoveryTarget), and would say so only once
// the database being replaced is gone: the only completed backup is named for it, several are not guessed
// among. An LSN it places by itself.
func (a *K8sBackupAdapter) positionRequest(ctx context.Context, src *domain.DatabaseInstance, req domain.RestoreRequest) (domain.RestoreRequest, error) {
	if err := a.refusePositionAfterRebuild(ctx, src.ProjectID, req); err != nil {
		return req, err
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
