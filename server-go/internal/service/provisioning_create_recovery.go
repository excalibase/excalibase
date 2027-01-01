package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Bug 65: a create runs in the pod that took the request. When that pod stops (every deploy does it) the row
// stays PROVISIONING and nothing builds it again. A create holds the project's lease for its whole life,
// the image pull included, and a lease nobody holds on a PROVISIONING project is a build that died.
//
// What is done with it: the project becomes FAILED with a plain reason, after what the build made is removed
// the way a failed build removes it. It is not built again for the customer: the password it was shown or
// chose lives only in the memory of the pod that died and in the answer the customer read, so a build with
// no one to give it would end with a password nobody knows. The customer's own retry of a failed project
// (same id, same slot, a password shown again) is what builds it, and it works as soon as the cleanup shows.

// CreateInterruptedReason is the stored reason of a create the platform stopped under. It names nothing of
// the cluster, so a customer reads it.
const CreateInterruptedReason = "the project's build was interrupted by a restart of the platform and what it had made was removed; try again"

// OperationCreate is the lease a project create holds for its whole build.
const OperationCreate ProjectOperation = "project create"

// createRemovalCleanup names, in the failed row's rollback log, the removal of what an interrupted create made.
// While it is there and not done, a pass finishes it and a retry waits.
const createRemovalCleanup = "remove what the interrupted project create made"

const noProvisionerFormat = "no provisioner for database type %s"

// holdCreate takes the lease of a project about to be created, before its row exists.
func (s *ProvisioningService) holdCreate(ctx context.Context, projectID string) (func(), error) {
	// The request owns the wait, not the build or its lease.
	release, claimed, err := s.claimer().Claim(ctx, projectID, OperationCreate)
	if err != nil {
		return nil, fmt.Errorf(banClaimFailure, OperationCreate, err)
	}
	if !claimed {
		return nil, fmt.Errorf(banBusyFormat, ErrProjectOperationRunning, projectID)
	}
	return release, nil
}

// buildLostProject reports whether a build must stop: the project is gone, or its row is no longer being
// built, because another pod settled a build whose lease was lost (bug 65).
func buildLostProject(err error) bool {
	return isProjectGone(err) || errors.Is(err, storage.ErrProjectStatusChanged)
}

// RecoverInterruptedCreates settles the creates whose process died: a project PROVISIONING with a database of
// its own whose lease nobody holds, or one already marked FAILED whose removal a pass did not finish. A build
// alive on another replica holds its lease and is left alone, as is everything the other recoveries own (an add,
// a read replica, a restore).
func (s *ProvisioningService) RecoverInterruptedCreates(ctx context.Context) []string {
	if s.older.mayRemove(ctx) != nil {
		return nil
	}
	all, err := s.store.FindAll()
	if err != nil {
		log.Printf("ERROR: list projects to recover interrupted creates: %v", err)
		return nil
	}
	var recovered []string
	for _, inst := range all {
		if !removalPending(inst, createRemovalCleanup) && !s.isCreateBuild(ctx, inst) {
			continue
		}
		if s.recoverInterruptedCreate(ctx, inst.ProjectID) {
			recovered = append(recovered, inst.ProjectID)
		}
	}
	return recovered
}

// isCreateBuild reports a row a create is building. A database added to a project made through the API has
// its own recovery (RecoverInterruptedContainerAdds), and so has an add into a project without one.
func (s *ProvisioningService) isCreateBuild(ctx context.Context, inst *domain.DatabaseInstance) bool {
	if inst.Status != string(domain.StatusProvisioning) || inst.NoDatabase || inst.IsReadReplica() || inst.RestoredFromProjectID != "" {
		return false
	}
	if s.containers == nil {
		return true
	}
	container, err := s.containers.ProjectForDatabase(ctx, inst.ProjectID)
	switch {
	case errors.Is(err, storage.ErrContainerNotFound):
		return true
	case err != nil:
		// Not read, so not known to be this recovery's: it looks again on the next pass.
		return false
	}
	return !container.Native
}

// recoverInterruptedCreate reports whether the project was settled. The row is fenced before anything is removed,
// and every step after that can run again, so a pass cut anywhere is finished by the next one.
func (s *ProvisioningService) recoverInterruptedCreate(ctx context.Context, projectID string) bool {
	inst, release, err := s.holdProject(ctx, projectID, OperationCreate, admitInterruptedRecovery)
	if err != nil {
		// A held lease is a build alive elsewhere; a changed status is a delete or a restore that came first.
		if !errors.Is(err, ErrProjectOperationRunning) && !errors.Is(err, storage.ErrProjectStatusChanged) {
			log.Printf("recover interrupted create of %s: %v", projectID, err)
		}
		return false
	}
	defer release()
	if inst.NoDatabase || inst.IsReadReplica() || inst.RestoredFromProjectID != "" {
		return false
	}
	building := inst.Status == string(domain.StatusProvisioning)
	if !building && !removalPending(inst, createRemovalCleanup) {
		return false // another pod settled it since the listing
	}
	// The logins are removed from the vault; a sealed one cannot, and a removal that stopped there would be
	// logged by every pass. The pass waits for it to open, as a delete does.
	if s.vault != nil && s.vault.Sealed() {
		return false
	}
	if building {
		if err := s.fenceBuild(inst, CreateInterruptedReason, createRemovalCleanup); err != nil {
			log.Printf("recover interrupted create of %s: mark it failed: %v", projectID, err)
			return false
		}
		countFailedOperation(metrics.OperationCreate, projectID, nil)
	}
	return s.finishCreateRemoval(ctx, inst)
}

// finishCreateRemoval removes what the interrupted create made and records the removal on the fenced row.
func (s *ProvisioningService) finishCreateRemoval(ctx context.Context, inst *domain.DatabaseInstance) bool {
	// A pass cut by a stop must still end its removal, as a pass that began is finished.
	cleanupCtx, cancel := provisioner.CleanupContext(ctx)
	defer cancel()
	rollback, err := s.undoInterruptedCreate(cleanupCtx, inst)
	if err != nil {
		log.Printf("ERROR: remove what the interrupted create of %s made: %v (tried again by the next pass)", inst.ProjectID, err)
		return false
	}
	// A narrow write: the rest of the fenced row may have changed since it was read.
	if err := s.store.RecordRollbackRetry(inst.ProjectID, rollback, inst.FailureReason, string(domain.StageFailed)); err != nil {
		log.Printf("ERROR: record the removal of the interrupted create of %s: %v", inst.ProjectID, err)
		return false
	}
	return true
}

// undoInterruptedCreate removes what a build that stopped may have made, as a failed build removes it: its
// logins, its schedule and its cluster. It answers the rollback log the failed row keeps, which is what lets
// the retry of a failed project prove the removal. A step that did not finish is an error, and nothing is recorded.
func (s *ProvisioningService) undoInterruptedCreate(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	if err := s.deleteDatabaseCredentials(inst.ProjectID); err != nil {
		return "", fmt.Errorf("delete the logins: %w", err)
	}
	if s.backupSchedules != nil && inst.DeploymentMode == domain.ModeDocker {
		if err := s.stopBackupSchedule(ctx, inst); err != nil {
			return "", fmt.Errorf("stop the backup schedule: %w", err)
		}
	}
	pc := provisioner.NewProvisionContext(nil, nil)
	if err := s.registerCreateRemoval(pc, inst); err != nil {
		return "", err
	}
	results := provisioner.ScopeCleanupResults(pc.Rollback(ctx), CreateInterruptedReason)
	for _, result := range results {
		if !result.OK {
			return "", fmt.Errorf("%s: %s", result.Name, result.Error)
		}
	}
	return provisioner.EncodeCleanupResults(results)
}

// registerCreateRemoval names the removal the build's own failure registers: the project's namespace on a
// cluster, the build on a single host.
func (s *ProvisioningService) registerCreateRemoval(pc *provisioner.ProvisionContext, inst *domain.DatabaseInstance) error {
	switch inst.DeploymentMode {
	case domain.ModeDocker:
		prov, ok := s.factory.Get(inst.DBType)
		if !ok {
			return fmt.Errorf(noProvisionerFormat, inst.DBType)
		}
		pc.RegisterCleanup(removeFailedBuildCleanup(inst.ProjectID), func(ctx context.Context) error {
			return prov.Deprovision(ctx, inst.Namespace, inst.ProjectID)
		})
	case domain.ModeK8s:
		if s.k8sClient == nil || !ownsItsNamespace(inst) {
			return fmt.Errorf("the namespace %q is not one a create made", inst.Namespace)
		}
		pc.RegisterCleanup(deleteNamespaceCleanup(inst.Namespace), func(ctx context.Context) error {
			return s.k8sClient.DeleteNamespace(ctx, inst.Namespace)
		})
	default:
		return storage.CheckDeploymentMode(inst.ProjectID, inst.DeploymentMode)
	}
	return nil
}

// RunCreateRecovery looks for interrupted creates now and then every interval until ctx ends. A deploy can
// stop the pod that held a build after the new pod's first look, so one look at start is not enough.
func (s *ProvisioningService) RunCreateRecovery(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		// A pass that began is finished: a settle cut in half would leave a row for the next pass anyway.
		if ids := s.RecoverInterruptedCreates(context.WithoutCancel(ctx)); len(ids) > 0 {
			log.Printf("settled interrupted project creates: %v", ids)
		}
		// Read replicas (EXC-1036) are looked for in the same pass: the same lease, the same look.
		if ids := s.RecoverInterruptedReplicas(context.WithoutCancel(ctx)); len(ids) > 0 {
			log.Printf("settled interrupted read replicas: %v", ids)
		}
		// And in-place restores that ended without recording how (EXC-1171).
		if ids := s.RecoverInterruptedInPlaceRestores(context.WithoutCancel(ctx)); len(ids) > 0 {
			log.Printf("stopped interrupted in-place restores: %v", ids)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
