package service

import (
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// settleBackupSchedule gives an enabled backup that names no schedule the
// platform's, and refuses one CloudNativePG would not run as written. A
// Docker project's backups are scheduled by the platform itself, so an empty
// schedule is left empty there.
func (s *ProvisioningService) settleBackupSchedule(req *domain.ProvisioningRequest) error {
	if req.Backup == nil || !req.Backup.Enabled {
		return nil
	}
	if req.Backup.Schedule == "" && s.backupDefaults != nil {
		req.Backup.Schedule = s.backupDefaults.Schedule
	}
	if req.Backup.Schedule == "" && s.defaultDeploymentMode == domain.ModeDocker {
		req.Backup.Schedule = defaultBackupSchedule
	}
	return k8s.ValidateBackupSchedule(req.Backup.Schedule)
}

// enforceBackupTierPolicy rejects backup requests on tiers that do not support backup.
func (s *ProvisioningService) enforceBackupTierPolicy(req *domain.ProvisioningRequest, tierType domain.TierType, tier config.TierConfig) error {
	if req.Backup != nil && req.Backup.Enabled && !tier.BackupEnabled && !s.selfHostedMode {
		return fmt.Errorf("backups are not available on %s tier", tierType)
	}
	return nil
}
