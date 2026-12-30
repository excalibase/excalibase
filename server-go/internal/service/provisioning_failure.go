package service

import (
	"context"
	"encoding/json"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

const warnRollbackLogFmt = "WARN: marshal rollback log: %v"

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

// recordProvisionFailure captures the failing stage and step and runs every
// registered compensation, newest first, keeping the log on the row.
func (s *ProvisioningService) recordProvisionFailure(
	ctx context.Context,
	inst *domain.DatabaseInstance,
	req domain.ProvisioningRequest,
	err error,
	pc *provisioner.ProvisionContext,
) {
	inst.FailureStage, inst.FailureStep, inst.FailureReason = provisionFailureOf(err, pc)
	s.reportBuildWithoutRoom(ctx, inst, err)

	log.Printf("Provisioning failed for %s at stage %s (%s): %v — running %d cleanup(s)",
		req.ProjectName, inst.FailureStage, inst.FailureStep, inst.FailureReason, pc.CleanupCount())

	results := provisioner.ScopeCleanupResults(pc.Rollback(ctx), inst.FailureReason)
	if logJSON, jerr := json.Marshal(results); jerr == nil {
		inst.RollbackLog = string(logJSON)
	} else {
		log.Printf(warnRollbackLogFmt, jerr)
	}
	for _, result := range results {
		if !result.OK {
			log.Printf("ERROR: rollback of %s: %s failed: %s", req.ProjectName, result.Name, result.Error)
		}
	}
}
