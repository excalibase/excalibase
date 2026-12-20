package service

import (
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// hostedBackupLimit is the limit a request is held to, or false on a self-hosted install: those pay for
// their own storage and keep the limits they always had (EXC-1045).
func (s *ProvisioningService) hostedBackupLimit(tier domain.TierType) (config.BackupLimit, bool, error) {
	if s.selfHostedMode {
		return config.BackupLimit{}, false, nil
	}
	limit, err := config.BackupLimitFor(tier)
	return limit, err == nil, err
}

// checkBackupLimits refuses a request for backups kept longer, or taken more often, than the plan allows. It
// runs on what a caller asked for, before any row, credential or object exists. A MySQL project's schedule is
// the plan's and a request that names one is refused elsewhere, so only its retention is checked here.
func (s *ProvisioningService) checkBackupLimits(req domain.ProvisioningRequest, tier domain.TierType) error {
	if req.Backup == nil {
		return nil
	}
	limit, hosted, err := s.hostedBackupLimit(tier)
	if err != nil || !hosted {
		return err
	}
	if err := limit.CheckRetention(req.Backup.Retention); err != nil {
		return err
	}
	if req.DBType == domain.MySQL {
		return nil
	}
	return limit.CheckSchedule(req.Backup.Schedule)
}

// settleBackupRetention gives an enabled backup that names no retention the plan's: with none, its archive
// would be kept forever. A retry of a failed build runs it too and keeps the number it was created with.
func (s *ProvisioningService) settleBackupRetention(req *domain.ProvisioningRequest, tier domain.TierType) error {
	if req.Backup == nil || !req.Backup.Enabled {
		return nil
	}
	limit, hosted, err := s.hostedBackupLimit(tier)
	if err != nil || !hosted {
		return err
	}
	req.Backup.Retention = limit.SettleRetention(req.Backup.Retention)
	return nil
}

// hostedRefusal gives a hosted caller the plan's limit where the request failed the range every install has:
// "365 days or fewer" would tell them 200 days is fine.
func (s *ProvisioningService) hostedRefusal(err error) error {
	if errors.Is(err, errBackupRetentionRange) && !s.selfHostedMode {
		return config.ErrBackupRetentionLimit
	}
	return err
}

// platformBackupPlan is the schedule and retention the platform gives a database it backs up without being
// asked: a restore into a new project and a promoted replica. Hosted, a default past the limit is brought
// back to it and logged; self-hosted takes the defaults as they are.
func (s *ProvisioningService) platformBackupPlan(tier domain.TierType, schedule string, retentionDays int) (string, int) {
	limit, hosted, err := s.hostedBackupLimit(tier)
	if err != nil || !hosted {
		return schedule, retentionDays
	}
	if limit.CheckSchedule(schedule) != nil {
		log.Printf("WARN: the platform's backup schedule %q is more often than the plan allows; using %q", schedule, defaultBackupSchedule)
		schedule = defaultBackupSchedule
	}
	if limit.CheckRetention(retentionDays) != nil {
		log.Printf("WARN: the platform's backup retention of %d days is past the plan's %d; using the plan's", retentionDays, limit.RetentionDays)
	}
	return schedule, min(limit.SettleRetention(retentionDays), limit.RetentionDays)
}

// refuseBackupLimits is checkBackupLimits as an add-database refusal: a 400 for the caller, with the limit as
// the reason.
func (s *ProvisioningService) refuseAddBackupLimits(req domain.ProvisioningRequest, tier domain.TierType) error {
	if err := s.checkBackupLimits(req, tier); err != nil {
		return fmt.Errorf(wrappedPair, ErrDatabaseRequestInvalid, err)
	}
	return nil
}
