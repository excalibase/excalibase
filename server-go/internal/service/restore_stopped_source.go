package service

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1561: a stopped database writes no more log, so the pause notes the latest moment it can be restored to.

var _ RestoreWindowAdvertiser = (*K8sBackupAdapter)(nil)

// lastRestorable is that moment, and false for a database that runs, or whose cluster notes none or cannot be
// read: the recovery then judges the time, as it does without the note.
func (a *K8sBackupAdapter) lastRestorable(ctx context.Context, inst *domain.DatabaseInstance) (time.Time, bool) {
	cluster, err := readCluster(ctx, a.k8sClient, k8s.CNPGClusterGVR, inst.Namespace, inst.Infra.PostgresCluster())
	if err != nil {
		log.Printf("WARN: restore %s: read the last moment of a stopped database: %v", inst.ProjectID, err)
		return time.Time{}, false
	}
	if cluster == nil {
		return time.Time{}, false
	}
	return k8s.LastRestorable(cluster)
}

func (a *K8sBackupAdapter) refusePastTheStop(ctx context.Context, inst *domain.DatabaseInstance, req domain.RestoreRequest) error {
	if req.TargetTime == nil {
		return nil
	}
	last, stopped := a.lastRestorable(ctx, inst)
	if !stopped || !req.TargetTime.After(last) {
		return nil
	}
	return &RestoreTargetError{Message: fmt.Sprintf("the database is paused and can be restored up to %s; choose that time or an earlier one, or a backup",
		last.UTC().Format(time.RFC3339))}
}

// RestoreWindow is the span a stopped database can be restored to. It is nil while the database runs, because its
// end moves on, and before the first completed backup.
func (a *K8sBackupAdapter) RestoreWindow(ctx context.Context, inst *domain.DatabaseInstance) (*RestoreWindow, error) {
	last, stopped := a.lastRestorable(ctx, inst)
	if !stopped {
		return nil, nil
	}
	completed, err := a.completedOnMajor(ctx, inst)
	if err != nil {
		log.Printf("WARN: backup list %s: the backups a stopped database can be restored from: %v", inst.ProjectID, err)
		return nil, nil
	}
	for _, backup := range completed {
		if earliest, err := time.Parse(time.RFC3339, backup.FinishedAt); err == nil && !earliest.After(last) {
			return &RestoreWindow{Earliest: earliest, Latest: last}, nil
		}
	}
	return nil, nil
}
