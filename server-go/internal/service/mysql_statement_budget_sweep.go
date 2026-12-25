package service

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// StatementBudgetHealer frees one running MySQL database's backups from the statement limit.
type StatementBudgetHealer interface {
	HealStatementBudget(ctx context.Context, namespace string, names domain.InfraNames) error
}

// MySQLStatementBudgetSweep keeps running MySQL databases without a server-wide statement limit (EXC-1260):
// one made before kept it, which cuts its own backup, and reads it again from its settings after a restart.
type MySQLStatementBudgetSweep struct {
	healers   map[domain.DeploymentMode]StatementBudgetHealer
	instances storage.InstanceStore
	leader    *Leadership
}

func NewMySQLStatementBudgetSweep(healers map[domain.DeploymentMode]StatementBudgetHealer, instances storage.InstanceStore,
	leader *Leadership) *MySQLStatementBudgetSweep {
	return &MySQLStatementBudgetSweep{healers: healers, instances: instances, leader: leader}
}

// Run sweeps every interval until ctx ends.
func (s *MySQLStatementBudgetSweep) Run(ctx context.Context, interval time.Duration) {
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
func (s *MySQLStatementBudgetSweep) Sweep(ctx context.Context) {
	leading, err := s.leader.IsLeader(ctx)
	if err != nil {
		log.Printf("ERROR: mysql statement budget sweep: leadership: %v", err)
		return
	}
	if !leading {
		return
	}
	projects, err := s.instances.FindAll()
	if err != nil {
		log.Printf("ERROR: mysql statement budget sweep: list projects: %v", err)
		return
	}
	for _, inst := range projects {
		healer := s.healers[inst.DeploymentMode]
		if healer == nil || inst.DBType != domain.MySQL || inst.NoDatabase || !domain.IsActive(inst.Status) {
			continue
		}
		if err := healer.HealStatementBudget(ctx, inst.Namespace, inst.Infra); err != nil {
			log.Printf("mysql statement budget sweep %s: %v", inst.ProjectID, err)
		}
	}
}
