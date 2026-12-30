package service

import (
	"context"
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ErrNoCompletedBackup refuses a restore that was left to go back to the
// project's newest backup when it has none that completed. Its words are shown.
var ErrNoCompletedBackup = errors.New("there is no completed backup of the database as it is now; take a backup first, restore to a time, or choose a backup from the list")

// backupInstant is when a backup's data was fixed: its finish, or its start
// where the engine does not record one. An unreadable time sorts first.
func backupInstant(ref BackupRef) time.Time {
	for _, raw := range []string{ref.FinishedAt, ref.StartedAt} {
		if at, err := time.Parse(time.RFC3339, raw); err == nil {
			return at
		}
	}
	return time.Time{}
}

// newestCompletedBackup is the backup a restore with nothing chosen goes back
// to. An unfinished or failed backup is no restore point.
func newestCompletedBackup(refs []BackupRef) (BackupRef, bool) {
	var newest BackupRef
	found := false
	for _, ref := range refs {
		if ref.Status != backupStatusCompleted {
			continue
		}
		if !found || backupInstant(ref).After(backupInstant(newest)) {
			newest, found = ref, true
		}
	}
	return newest, found
}

// LatestRestorePoint is the newest completed backup of projectID's database as it stands, or nil when
// it has none: what a restore with nothing chosen goes back to.
func (s *BackupService) LatestRestorePoint(ctx context.Context, projectID string) (*BackupRef, error) {
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil {
		return nil, storage.ReadFailed(theProject, err)
	}
	if inst == nil {
		return nil, fmt.Errorf(errProjectNotFoundFmt, projectID)
	}
	adapter, err := s.adapterFor(inst)
	if err != nil {
		return nil, err
	}
	refs, err := adapter.List(ctx, inst)
	if err != nil {
		return nil, err
	}
	newest, ok := newestLiveBackup(refs, inst.RollbackLog)
	if !ok {
		return nil, nil
	}
	return &newest, nil
}

// PinLatestBackup names, in a request that left the choice to the platform,
// the newest backup that has completed now. It is called before a safety
// backup is taken, so that backup is never the answer. A request that names a
// backup or a point, and a copy of now, are returned unchanged.
func (s *BackupService) PinLatestBackup(ctx context.Context, inst *domain.DatabaseInstance, req domain.RestoreRequest) (domain.RestoreRequest, error) {
	if !req.AsksForLatestBackup() {
		return req, nil
	}
	adapter, err := s.adapterFor(inst)
	if err != nil {
		return req, err
	}
	refs, err := adapter.List(ctx, inst)
	if err != nil {
		return req, fmt.Errorf(listBackupsFailed, inst.ProjectID, err)
	}
	newest, ok := newestLiveBackup(refs, inst.RollbackLog)
	if !ok {
		return req, ErrNoCompletedBackup
	}
	req.BackupID = newest.ID
	return req, nil
}
