package service

import (
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// A build whose lease nobody holds is settled in an order that survives the build still being alive: the row is
// fenced first (FAILED, with its removal pending), then what the build made is removed, then the removal is
// recorded. The build's own writes land only on a PROVISIONING row, so after the fence it can no longer make the
// row ACTIVE over parts that are being removed. A pass cut after the fence is finished by the next one.

// pendingRemoval is the rollback log of a row that is fenced but whose removal, named cleanup, is not done.
func pendingRemoval(cleanup string) (string, error) {
	return provisioner.EncodeCleanupResults([]provisioner.CleanupResult{{Name: cleanup, OK: false, Error: "not finished"}})
}

// removalPending reports a FAILED row whose removal named cleanup is not done.
func removalPending(inst *domain.DatabaseInstance, cleanup string) bool {
	if inst.Status != string(domain.StageFailed) {
		return false
	}
	for _, result := range parseRollbackLog(inst.RollbackLog) {
		if result.Name == cleanup && !result.OK {
			return true
		}
	}
	return false
}

// admitInterruptedRecovery admits a row still building or one failed, which may have its removal pending.
func admitInterruptedRecovery(projectID, status string) error {
	if status == string(domain.StatusProvisioning) || status == string(domain.StageFailed) {
		return nil
	}
	return requireBuilding(projectID, status)
}

// fenceBuild turns a PROVISIONING row into FAILED, with the removal named cleanup pending, before anything is
// removed. If the build wrote ACTIVE first, the write is refused and nothing may be removed.
func (s *ProvisioningService) fenceBuild(inst *domain.DatabaseInstance, reason, cleanup string) error {
	pending, err := pendingRemoval(cleanup)
	if err != nil {
		return err
	}
	inst.FailureReason = reason
	inst.FailureStage, inst.FailureStep = inst.CurrentStage, inst.CurrentStep
	inst.RollbackLog = pending
	inst.Status = string(domain.StageFailed)
	inst.CurrentStage = domain.StageFailed
	return s.store.UpdateIfStatus(inst, string(domain.StatusProvisioning))
}
