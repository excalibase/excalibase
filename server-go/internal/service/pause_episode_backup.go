package service

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// episodeBackup returns the backup already taken for the pause episode in
// flight, or "" when a fresh one is needed. It is reused only while it is
// still the project's newest backup, still inside the reuse window and has
// not failed — anything else is not the recovery point a pause now would produce.
func (s *PauseService) episodeBackup(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	if inst.PauseBackupID == "" || inst.PauseBackupAt == nil {
		return "", nil
	}
	if time.Since(inst.PauseBackupAt.Time) >= pauseBackupReuseWindow {
		log.Printf("pause %s: the episode's backup %s is older than %s; taking a fresh one",
			inst.ProjectID, inst.PauseBackupID, pauseBackupReuseWindow)
		return "", nil
	}
	latest, err := s.backups.LatestBackupID(ctx, inst.ProjectID)
	if err != nil {
		return "", fmt.Errorf("read latest backup: %w", err)
	}
	if latest != inst.PauseBackupID {
		log.Printf("pause %s: the episode's backup %s is no longer the newest; taking a fresh one",
			inst.ProjectID, inst.PauseBackupID)
		return "", nil
	}
	status, err := s.backups.BackupStatus(ctx, inst.ProjectID, inst.PauseBackupID)
	if err != nil {
		return "", fmt.Errorf("read backup status: %w", err)
	}
	if status == backupStatusFailed {
		return "", nil
	}
	return inst.PauseBackupID, nil
}

// rememberEpisodeBackup records the backup this pause episode is waiting on,
// pinned to PAUSING so it cannot land on a project something else moved.
func (s *PauseService) rememberEpisodeBackup(ctx context.Context, inst *domain.DatabaseInstance, backupID string) error {
	inst.PauseBackupID = backupID
	inst.PauseBackupAt = &domain.FlexTime{Time: time.Now()}
	return s.persistFrom(ctx, inst, string(domain.StatusPausing))
}
