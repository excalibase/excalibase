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

// EXC-1036: a read replica is built in the pod that took the request, and its copy of the source can run for
// hours. When that pod stops (every deploy does it) the row stayed PROVISIONING for good, with a login on the
// source, a namespace and a cluster nobody owned. The build now holds a lease for its whole life, as a project
// create does (bug 65), and whichever pod is alive settles a replica whose lease nobody holds.
//
// The lease is not the project's own: a replica can always be deleted, however long its copy runs, and the
// project's lease would make a delete wait for the build. The build's lease is kept under a key of its own.

// OperationReplicaBuild is the lease a replica's build holds for its whole life.
const OperationReplicaBuild ProjectOperation = "read replica build"

// ReplicaInterruptedReason is the stored reason of a replica the platform stopped under. It names nothing of
// the cluster, so a customer reads it. A failed replica still counts against the plan's replicas per source,
// so the way on is to delete it and make another.
const ReplicaInterruptedReason = "the replica's build was interrupted by a restart of the platform and what it had made was removed; delete this replica and create it again"

// replicaRemovalCleanup names, in the failed row's rollback log, the removal of what an interrupted build made.
// While it is not done the log says so, and the next pass finishes it.
const replicaRemovalCleanup = "remove what the interrupted read replica made"

// pendingRemoval is the rollback log of a replica whose settling is fenced but whose removal is not done.
func pendingRemoval() (string, error) {
	return provisioner.EncodeCleanupResults([]provisioner.CleanupResult{{Name: replicaRemovalCleanup, OK: false, Error: "not finished"}})
}

func doneRemoval() (string, error) {
	return provisioner.EncodeCleanupResults([]provisioner.CleanupResult{{Name: replicaRemovalCleanup, OK: true}})
}

// removalPending reports a FAILED replica whose interrupted build is not yet removed.
func removalPending(inst *domain.DatabaseInstance) bool {
	if inst.Status != string(domain.StageFailed) {
		return false
	}
	for _, result := range parseRollbackLog(inst.RollbackLog) {
		if result.Name == replicaRemovalCleanup && !result.OK {
			return true
		}
	}
	return false
}

// admitReplicaRecovery admits a replica still building or one failed with its removal pending.
func admitReplicaRecovery(projectID, status string) error {
	if status == string(domain.StatusProvisioning) || status == string(domain.StageFailed) {
		return nil
	}
	return requireBuilding(projectID, status)
}

// replicaBuildKey is the lease key of a replica's build.
func replicaBuildKey(replicaID string) string { return replicaID + "/build" }

// replicaInterruptedUndoer is a builder that can remove what a build that stopped made, and put the source back.
type replicaInterruptedUndoer interface {
	UndoInterruptedReplica(ctx context.Context, replica *domain.DatabaseInstance) error
}

// holdReplicaBuild takes the lease of a replica about to be admitted, before its row exists.
func (s *ProvisioningService) holdReplicaBuild(ctx context.Context, replicaID string) (func(), error) {
	// The request that asked for the replica does not own the build or its lease.
	release, claimed, err := s.claimer().Claim(context.WithoutCancel(ctx), replicaBuildKey(replicaID), OperationReplicaBuild)
	if err != nil {
		return nil, fmt.Errorf(banClaimFailure, OperationReplicaBuild, err)
	}
	if !claimed {
		return nil, fmt.Errorf(banBusyFormat, ErrProjectOperationRunning, replicaID)
	}
	return release, nil
}

// RecoverInterruptedReplicas settles the replicas whose build died: PROVISIONING with a build lease nobody
// holds. A build alive on another pod holds its lease and is left alone.
func (s *ProvisioningService) RecoverInterruptedReplicas(ctx context.Context) []string {
	all, err := s.store.FindAll()
	if err != nil {
		log.Printf("ERROR: list projects to recover interrupted replicas: %v", err)
		return nil
	}
	var recovered []string
	for _, inst := range all {
		if !inst.IsReadReplica() || (inst.Status != string(domain.StatusProvisioning) && !removalPending(inst)) {
			continue
		}
		if s.recoverInterruptedReplica(ctx, inst.ProjectID) {
			recovered = append(recovered, inst.ProjectID)
		}
	}
	return recovered
}

// recoverInterruptedReplica reports whether the replica was settled. Every step before the last write can run
// again, so a pass cut anywhere leaves the row PROVISIONING for the next one.
func (s *ProvisioningService) recoverInterruptedReplica(ctx context.Context, replicaID string) bool {
	releaseBuild, claimed, err := s.claimer().Claim(ctx, replicaBuildKey(replicaID), OperationReplicaBuild)
	if err != nil {
		log.Printf("recover interrupted replica %s: %v", replicaID, err)
		return false
	}
	if !claimed {
		return false // the build is alive
	}
	defer releaseBuild()
	// The project's own lease: a delete that holds it owns the replica now.
	inst, release, err := s.holdProject(ctx, replicaID, OperationReplicaBuild, admitReplicaRecovery)
	if err != nil {
		if !errors.Is(err, ErrProjectOperationRunning) && !errors.Is(err, storage.ErrProjectStatusChanged) {
			log.Printf("recover interrupted replica %s: %v", replicaID, err)
		}
		return false
	}
	defer release()
	if !inst.IsReadReplica() || (inst.Status != string(domain.StatusProvisioning) && !removalPending(inst)) {
		return false
	}
	// The login is removed from the vault; a sealed one cannot, so the pass waits for it to open.
	if s.vault != nil && s.vault.Sealed() {
		return false
	}
	undoer, ok := s.replicaBuilder.(replicaInterruptedUndoer)
	if !ok {
		return false
	}
	if inst.Status == string(domain.StatusProvisioning) && !s.fenceReplicaBuild(inst) {
		return false
	}
	return s.finishReplicaRemoval(ctx, inst, undoer)
}

// finishReplicaRemoval removes what the interrupted build made and records that it is removed. Every step can
// run again, so a pass cut anywhere is finished by the next one.
func (s *ProvisioningService) finishReplicaRemoval(ctx context.Context, inst *domain.DatabaseInstance, undoer replicaInterruptedUndoer) bool {
	replicaID := inst.ProjectID
	// A pass cut by a stop must still end its removal, as a pass that began is finished.
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), replicaUndoLimit)
	defer cancel()
	if err := undoer.UndoInterruptedReplica(cleanupCtx, inst); err != nil {
		log.Printf("ERROR: remove what the interrupted replica %s made: %v (tried again by the next pass)", replicaID, err)
		return false
	}
	done, err := doneRemoval()
	if err != nil {
		log.Printf("ERROR: encode the removal of replica %s: %v", replicaID, err)
		return false
	}
	inst.RollbackLog = done
	if err := s.store.UpdateIfStatus(inst, string(domain.StageFailed)); err != nil {
		log.Printf("ERROR: record the removal of the interrupted replica %s: %v", replicaID, err)
		return false
	}
	return true
}

// fenceReplicaBuild turns a PROVISIONING replica into FAILED, with its removal pending, before anything is
// removed. The build's own writes (touch, activate) land only on a PROVISIONING row, so a build whose lease was
// lost with a database connection, and that is in fact still alive, can no longer make the row ACTIVE after its
// namespace is gone; and if it wrote ACTIVE first, this write is refused and nothing is removed.
func (s *ProvisioningService) fenceReplicaBuild(inst *domain.DatabaseInstance) bool {
	pending, err := pendingRemoval()
	if err != nil {
		log.Printf("ERROR: encode the removal of replica %s: %v", inst.ProjectID, err)
		return false
	}
	inst.FailureReason = ReplicaInterruptedReason
	inst.FailureStage, inst.FailureStep = inst.CurrentStage, inst.CurrentStep
	inst.RollbackLog = pending
	inst.Status = string(domain.StageFailed)
	inst.CurrentStage = domain.StageFailed
	if err := s.store.UpdateIfStatus(inst, string(domain.StatusProvisioning)); err != nil {
		log.Printf("recover interrupted replica %s: the build moved on first: %v", inst.ProjectID, err)
		return false
	}
	return true
}
