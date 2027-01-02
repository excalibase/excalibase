package service

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// recordRetainedBackups is the teardown step that dates a kept backup set for
// purging. Without a backup target no backups were ever written, so there is
// nothing to record.
func (s *ProvisioningService) recordRetainedBackups(_ context.Context, inst *domain.DatabaseInstance) error {
	if _, ok := s.BackupStorage(); !ok {
		return nil
	}
	if s.backupPurger == nil {
		return fmt.Errorf("record retained backups for %s: %w", inst.ProjectID, ErrBackupPurgeNotConfigured)
	}
	now := s.deletionClock()
	return s.retainedBackups.RecordRetainedBackups(storage.RetainedBackup{
		ProjectID:      inst.ProjectID,
		OrgID:          inst.OrgID,
		DeploymentMode: inst.DeploymentMode,
		DeletedAt:      now,
		PurgeAfter:     now.Add(RetainedBackupPeriod),
	})
}

// PurgeDueRetainedBackups deletes the kept backups of every deleted project
// whose retention has ended. A failed purge keeps its record for the next pass.
func (s *ProvisioningService) PurgeDueRetainedBackups(ctx context.Context) RetainedBackupSweepReport {
	if s.older.mayRemove(ctx) != nil {
		return RetainedBackupSweepReport{}
	}
	var report RetainedBackupSweepReport
	if s.retainedBackups == nil {
		return report
	}
	due, err := s.retainedBackups.DueRetainedBackups(s.deletionClock())
	if err != nil {
		log.Printf("retained backup sweep: list: %v", err)
		return report
	}
	for _, kept := range due {
		if err := s.purgeRetained(ctx, kept); err != nil {
			log.Printf("retained backup sweep: %s: %v", kept.ProjectID, err)
			report.Failed = append(report.Failed, kept.ProjectID)
			continue
		}
		report.Purged = append(report.Purged, kept.ProjectID)
	}
	return report
}

func (s *ProvisioningService) purgeRetained(ctx context.Context, kept storage.RetainedBackup) error {
	if s.backupPurger == nil {
		return ErrBackupPurgeNotConfigured
	}
	deleted, err := s.backupPurger.PurgeRetained(ctx, kept)
	if err != nil && !errors.Is(err, ErrNoBackupsForMode) {
		return err
	}
	log.Printf("action=purge_retained_backups project=%s deleted=%d", kept.ProjectID, deleted)
	return s.retainedBackups.DeleteRetainedBackups(kept.ProjectID)
}
