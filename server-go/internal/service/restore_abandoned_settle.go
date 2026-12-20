package service

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1036: a restore or copy into a new project runs in the pod that took it, and its heartbeat is the proof
// it is alive (the same proof a create's lease is: a job a live pod beats for is never touched). When the pod
// stops, the sweep used to fail the job and leave the target as "restore stopped", where it could only be
// deleted; a restore that had not yet filed its row left its namespace and cluster behind with nothing naming
// them. The sweep now removes what the restore made, then fails the job with a reason that says to start it
// again. The source is only ever read by a restore, so nothing is done to it.
//
// A restore in place replaces a live database and keeps the older, careful handling.

const (
	// abandonedNewProjectReason is what a caller reads on a restore into a new project that was settled.
	abandonedNewProjectReason = "the process running this restore stopped, so what it had made was removed and nothing was changed on the source; start the restore again from the same backup"
	// abandonedServingReason is the same stop after the copy was complete and checked.
	abandonedServingReason = "the process running this restore stopped after the new project was complete; the project is running, and there is nothing to start again"
)

// RestoreTargetSettler removes what an abandoned restore into a new project made. It reports served when the
// target turned out to be complete and running, which is then left as it is.
type RestoreTargetSettler interface {
	SettleAbandonedRestore(ctx context.Context, job domain.RestoreJob) (served bool, err error)
}

// SettleAbandonedRestore removes the target a restore into a new project left. Every step can run again, so a
// pass cut anywhere is finished by the next one.
func (s *ProvisioningService) SettleAbandonedRestore(ctx context.Context, job domain.RestoreJob) (bool, error) {
	if job.NewProjectID == "" || job.NewProjectID == job.SourceProjectID {
		return false, fmt.Errorf("restore job %s names no new project", job.ID)
	}
	row, err := s.store.FindByProjectID(job.NewProjectID)
	if err != nil {
		return false, fmt.Errorf("read the restore's target: %w", err)
	}
	if row != nil {
		return s.settleTargetRow(ctx, job, row)
	}
	return false, s.removeUnfiledRestore(ctx, job)
}

// settleTargetRow handles a target whose row exists. Only a copy this job was making is removed; a project
// being deleted already has an owner, and a complete one is left running.
func (s *ProvisioningService) settleTargetRow(ctx context.Context, job domain.RestoreJob, row *domain.DatabaseInstance) (bool, error) {
	if row.RestoredFromProjectID != job.SourceProjectID {
		return false, fmt.Errorf("project %s is not a copy of %s; left alone", row.ProjectID, job.SourceProjectID)
	}
	switch row.Status {
	case string(domain.StatusActive):
		return true, nil
	case string(domain.StatusRestoring), string(domain.StageFailed):
		return false, s.Deprovision(ctx, row.ProjectID)
	default:
		// A delete or a pause owns it now.
		return false, nil
	}
}

// removeUnfiledRestore removes what a restore made before it filed the copy's row: on a cluster, its namespace
// (which holds the cluster and the object-store secret); on a single host, its containers and port.
func (s *ProvisioningService) removeUnfiledRestore(ctx context.Context, job domain.RestoreJob) error {
	source, err := s.store.FindByProjectID(job.SourceProjectID)
	if err != nil {
		return fmt.Errorf("read the restore's source: %w", err)
	}
	if source == nil {
		// Nothing says which organisation or host the copy was made on.
		log.Printf("restore %s: the source is gone; what the copy %s made before its row cannot be named", job.ID, job.NewProjectID)
		return nil
	}
	cleanupCtx, cancel := provisioner.CleanupContext(ctx)
	defer cancel()
	switch source.DeploymentMode {
	case domain.ModeDocker:
		prov, ok := s.factory.Get(source.DBType)
		if !ok {
			return fmt.Errorf(noProvisionerFormat, source.DBType)
		}
		return prov.Deprovision(cleanupCtx, provisioner.DatabaseContainerName(job.NewProjectID), job.NewProjectID)
	case "", domain.ModeK8s:
		if s.k8sClient == nil {
			return errors.New("no cluster client to remove the restore's namespace")
		}
		return s.k8sClient.DeleteNamespace(cleanupCtx, fmt.Sprintf(namespaceFormat, source.OrgID, job.NewProjectID))
	default:
		return storage.CheckDeploymentMode(source.ProjectID, source.DeploymentMode)
	}
}
