package service

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// handleProvisionFailure captures the failing stage/step, runs all registered
// compensation actions in LIFO order, persists the rollback log, and returns a
// failure response. Cleanup errors are captured per-action but never stop the
// rollback or return an error — the DB row surfaces the partial state.
func (s *ProvisioningService) handleProvisionFailure(
	ctx context.Context,
	inst *domain.DatabaseInstance,
	req domain.ProvisioningRequest,
	err error,
	pc *provisioner.ProvisionContext,
) *domain.ProvisioningResponse {
	s.recordProvisionFailure(ctx, inst, req, err, pc)
	inst.Status = string(domain.StageFailed)
	inst.CurrentStage = domain.StageFailed
	// Protection starts at ACTIVE. The last write of a build may have failed after it was set, and a
	// protected failed project can be neither retried nor deleted (EXC-1203).
	inst.DeletionProtection = nil
	return s.saveProvisionFailure(inst)
}
