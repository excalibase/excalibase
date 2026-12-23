package service

import (
	"context"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/logsafe"
)

// AwakeHolder holds a serverless database awake (warmpool.Keeper).
type AwakeHolder interface {
	Hold(ctx context.Context, namespace, cluster, projectID, owner string) (release func(), changed bool, err error)
}

// SetAwakeHolder wires the warm pool's holds; without it nothing sleeps.
func (s *ProvisioningService) SetAwakeHolder(holder AwakeHolder) { s.awakeHolder = holder }

// holdAwake keeps the project's database awake for one operation, waking it
// first when it sleeps. The caller holds the project (holdProject) and calls
// release before it lets the project go. A database that was woken, or whose
// sleep or wake was under way, gets its watchers back here.
func (s *ProvisioningService) holdAwake(ctx context.Context, inst *domain.DatabaseInstance, op ProjectOperation) (func(), error) {
	if s.awakeHolder == nil || inst.DBType != domain.PostgreSQL {
		return func() {}, nil
	}
	release, changed, err := s.awakeHolder.Hold(ctx, inst.Namespace, inst.Infra.PostgresCluster(), inst.ProjectID, string(op))
	if err != nil {
		return nil, fmt.Errorf("wake the database for %s: %w", op, err)
	}
	if changed {
		restart := s.restartWatchers
		if restart == nil {
			restart = s.RestartReplication
		}
		if err := restart(ctx, inst); err != nil {
			// The database serves; only realtime is missing.
			log.Printf("ERROR: serverless: restart the watchers of %s after %s woke it: %v", logsafe.Value(inst.ProjectID), op, err)
		}
	}
	return release, nil
}
