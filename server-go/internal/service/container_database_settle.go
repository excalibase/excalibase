package service

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-943: a failed add leaves its project container without the database and with the reason on it.

// settleFailedContainerAdd keeps a failed add's reason on the project and removes the FAILED database
// the way a delete removes one, backups included, so the project is empty and the add can be tried
// again. A row a teardown took is left to it. A removal that stops leaves the row in its deletion
// status, where a delete resumes it.
func (s *ProvisioningService) settleFailedContainerAdd(ctx context.Context, projectID, containerID string) {
	row, err := s.store.FindByProjectID(projectID)
	if err != nil || row == nil || row.Status != string(domain.StageFailed) {
		log.Printf("failed add of %s into %s is not this build's to settle", projectID, containerID)
		return
	}
	if !s.recordContainerAddFailure(ctx, containerID, domain.ForAddedDatabase(row.FailureReason)) {
		return
	}
	if err := s.DeprovisionWithOptions(ctx, projectID, DeprovisionOptions{DeleteBackups: DeleteBackupsOption(true)}); err != nil {
		log.Printf("ERROR: remove the failed add %s of %s: %v", projectID, containerID, err)
	}
}

// RecoverInterruptedContainerAdds finishes what a process that died mid-add left in a project made
// through the API: a database row still PROVISIONING whose lease nobody holds. It is settled as a
// failed add is, with the interruption as the reason. Run at start; a build alive on another replica
// holds its lease and is left alone.
func (s *ProvisioningService) RecoverInterruptedContainerAdds(ctx context.Context) []string {
	if s.older.mayRemove(ctx) != nil {
		return nil
	}
	if s.containers == nil {
		return nil
	}
	all, err := s.store.FindAll()
	if err != nil {
		log.Printf("ERROR: list databases to recover interrupted adds: %v", err)
		return nil
	}
	var recovered []string
	for _, inst := range all {
		if inst.NoDatabase || inst.Status != domain.StatusProvisioning {
			continue
		}
		container, err := s.containers.ProjectForDatabase(ctx, inst.ProjectID)
		if err != nil || !container.Native {
			continue
		}
		if s.recoverContainerAdd(ctx, inst.ProjectID, container.ID) {
			recovered = append(recovered, inst.ProjectID)
		}
	}
	return recovered
}

// recoverContainerAdd reports whether the interrupted add is gone. A build whose lease is held is alive
// elsewhere and is left without a word; a read replica is refused by the lease's own rules.
func (s *ProvisioningService) recoverContainerAdd(ctx context.Context, projectID, containerID string) bool {
	if err := s.markAddInterrupted(ctx, projectID); err != nil {
		if !errors.Is(err, ErrProjectOperationRunning) {
			log.Printf("recover interrupted add of %s into %s: %v", projectID, containerID, err)
		}
		return false
	}
	s.settleFailedContainerAdd(ctx, projectID, containerID)
	left, err := s.store.FindByProjectID(projectID)
	return err == nil && left == nil
}

// markAddInterrupted records, under the build's lease, that the build was cut short.
func (s *ProvisioningService) markAddInterrupted(ctx context.Context, projectID string) error {
	inst, release, err := s.holdProject(ctx, projectID, OperationAddDatabase, requireBuilding)
	if err != nil {
		return err
	}
	defer release()
	inst.FailureReason = AddInterruptedReason
	inst.FailureStage, inst.FailureStep = inst.CurrentStage, inst.CurrentStep
	inst.Status = string(domain.StageFailed)
	inst.CurrentStage = domain.StageFailed
	if err := s.store.UpdateIfStatus(inst, domain.StatusProvisioning); err != nil {
		return err
	}
	countFailedOperation(metrics.OperationAddDatabase, projectID, nil)
	return nil
}

// RunContainerAddRecovery looks for interrupted adds now and then every interval until ctx ends. A deploy
// can stop the pod that held a build after the new pod's first look, so one look at start is not enough.
func (s *ProvisioningService) RunContainerAddRecovery(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		// A pass that began is finished: a settle cut in half would leave a row for the next pass anyway.
		// A database added to a project created without one (EXC-1166).
		if ids := s.RecoverInterruptedDatabaseAdds(context.WithoutCancel(ctx)); len(ids) > 0 {
			log.Printf("recovered interrupted database adds: %v", ids)
		}
		if ids := s.RecoverInterruptedContainerAdds(context.WithoutCancel(ctx)); len(ids) > 0 {
			log.Printf("recovered interrupted database adds in project containers: %v", ids)
		}
		if ids := s.RecoverInterruptedHeldRestores(context.WithoutCancel(ctx)); len(ids) > 0 {
			log.Printf("removed databases of held backup restores the process did not finish: %v", ids)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// recordContainerAddFailure keeps the reason of a failed add on the container, and says whether it did.
func (s *ProvisioningService) recordContainerAddFailure(ctx context.Context, containerID, reason string) bool {
	err := s.containers.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		return w.RecordAddFailure(ctx, containerID, reason)
	})
	if err != nil {
		log.Printf("ERROR: record the failed add on %s: %v", containerID, err)
		return false
	}
	return true
}
