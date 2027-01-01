package service

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// BackupScheduleMover puts a project's MOCO BackupPolicy on a schedule and
// reports whether it had to write it.
type BackupScheduleMover interface {
	EnsureBackupSchedule(ctx context.Context, namespace, projectID, schedule string) (bool, error)
}

// MySQLBackupScheduleSweep keeps every MySQL project's backups on the plan's
// schedule (EXC-1084): a project made when MySQL backed up hourly or every 6
// hours has a BackupPolicy that nothing else rewrites, so the leader does it
// once and then checks it on every pass, like the egress wait sweep.
type MySQLBackupScheduleSweep struct {
	claimer   ProjectOperationClaimer
	mover     BackupScheduleMover
	instances storage.InstanceStore
	leader    *Leadership
}

func NewMySQLBackupScheduleSweep(mover BackupScheduleMover, instances storage.InstanceStore, leader *Leadership, claimer ProjectOperationClaimer) *MySQLBackupScheduleSweep {
	return &MySQLBackupScheduleSweep{mover: mover, instances: instances, leader: leader, claimer: claimerOrInProcess(claimer)}
}

// Run sweeps every interval until ctx ends.
func (s *MySQLBackupScheduleSweep) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		s.Sweep(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Sweep is one pass; a project's failure is logged and the next goes on.
func (s *MySQLBackupScheduleSweep) Sweep(ctx context.Context) {
	leading, err := s.leader.IsLeader(ctx)
	if err != nil {
		log.Printf("ERROR: mysql backup schedule sweep: leadership: %v", err)
		return
	}
	if !leading {
		return
	}
	projects, err := s.instances.FindAll()
	if err != nil {
		log.Printf("ERROR: mysql backup schedule sweep: list projects: %v", err)
		return
	}
	for _, inst := range projects {
		if inst.DBType != domain.MySQL || inst.NoDatabase || !domain.IsActive(inst.Status) || !backupsOn(inst) {
			continue
		}
		if err := s.move(ctx, inst); err != nil {
			log.Printf("ERROR: mysql backup schedule sweep %s: %v", inst.ProjectID, err)
		}
	}
}

// move puts one project on the plan's schedule: its policy on Kubernetes
// (a single host's interval reads the plan on its own), then its row.
func (s *MySQLBackupScheduleSweep) move(ctx context.Context, inst *domain.DatabaseInstance) error {
	schedule, err := config.MySQLBackupSchedule(inst.Tier)
	if err != nil {
		return err
	}
	if inst.DeploymentMode == domain.ModeK8s {
		changed, err := s.mover.EnsureBackupSchedule(ctx, inst.Namespace, inst.ProjectID, schedule)
		if err != nil {
			return err
		}
		if changed {
			log.Printf("backups of %s moved from %q to %q", inst.ProjectID, inst.BackupSchedule, schedule)
		}
	}
	return s.record(ctx, inst.ProjectID, schedule)
}

// record writes the schedule on the project's row, read again so that nothing
// another writer changed since the pass began is put back.
func (s *MySQLBackupScheduleSweep) record(ctx context.Context, projectID, schedule string) error {
	release, claimed, err := claimerOrInProcess(s.claimer).Claim(ctx, projectID, OperationMaintenance)
	if err != nil {
		return err
	}
	if !claimed {
		return nil // busy: the next pass does it
	}
	defer release()
	row, err := s.instances.FindByProjectID(projectID)
	if err != nil || row == nil || row.BackupSchedule == schedule {
		return err
	}
	row.BackupSchedule = schedule
	return s.instances.UpdateIfStatus(row, row.Status)
}
