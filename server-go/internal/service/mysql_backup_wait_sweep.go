package service

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// BackupEgressWaiter tends a project's MOCO backup runs: they wait for their
// egress, and give their work disks back once finished.
type BackupEgressWaiter interface {
	EnsureBackupEgressWait(ctx context.Context, namespace, projectID string) (bool, error)
	ReleaseFinishedJobDisks(ctx context.Context, namespace, projectID string) error
	k8s.NamespaceProber
}

// MySQLBackupWaitSweep keeps every Kubernetes MySQL project's backup CronJob
// waiting for its egress (EXC-586): one made before the wait existed, or
// remade by MOCO outside the platform's flows, gets it on the next pass. Each
// pass also frees the disks of finished runs (EXC-1176).
type MySQLBackupWaitSweep struct {
	waiter    BackupEgressWaiter
	instances storage.InstanceStore
	leader    *Leadership
}

func NewMySQLBackupWaitSweep(waiter BackupEgressWaiter, instances storage.InstanceStore, leader *Leadership) *MySQLBackupWaitSweep {
	return &MySQLBackupWaitSweep{waiter: waiter, instances: instances, leader: leader}
}

// runningKubeMySQLWithBackups is a running Kubernetes MySQL project whose
// backups are on: what MOCO backs up and the MySQL sweeps tend.
func runningKubeMySQLWithBackups(inst *domain.DatabaseInstance) bool {
	return inst.DBType == domain.MySQL && inst.DeploymentMode == domain.ModeK8s && !inst.NoDatabase &&
		domain.IsActive(inst.Status) && backupsOn(inst)
}

func kubeMySQLWithNamespace(inst *domain.DatabaseInstance) bool {
	return inst.DBType == domain.MySQL && inst.DeploymentMode == domain.ModeK8s && !inst.NoDatabase && inst.Namespace != ""
}

// Run sweeps every interval until ctx ends.
func (s *MySQLBackupWaitSweep) Run(ctx context.Context, interval time.Duration) {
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
func (s *MySQLBackupWaitSweep) Sweep(ctx context.Context) {
	leading, err := s.leader.IsLeader(ctx)
	if err != nil {
		log.Printf("ERROR: mysql backup wait sweep: leadership: %v", err)
		return
	}
	if !leading {
		return
	}
	projects, err := s.instances.FindAll()
	if err != nil {
		log.Printf("ERROR: mysql backup wait sweep: list projects: %v", err)
		return
	}
	for _, inst := range projects {
		if !kubeMySQLWithNamespace(inst) {
			continue
		}
		// A paused project, or one with backups since turned off, still has
		// the pods of its earlier runs.
		err := s.waiter.ReleaseFinishedJobDisks(ctx, inst.Namespace, inst.ProjectID)
		if err != nil && !k8s.DeletedProjectNamespaceGone(ctx, s.waiter, inst) {
			log.Printf("ERROR: mysql backup wait sweep %s: release job disks: %v", inst.ProjectID, err)
		}
		if !runningKubeMySQLWithBackups(inst) {
			continue
		}
		if _, err := s.waiter.EnsureBackupEgressWait(ctx, inst.Namespace, inst.ProjectID); err != nil {
			log.Printf("ERROR: mysql backup wait sweep %s: %v", inst.ProjectID, err)
		}
	}
}
