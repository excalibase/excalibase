package service

import (
	"context"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// rebuildSingleHostProject builds a failed single-host project again. The
// project is its own database container there, so the failed build's removal
// (proven by vetFailedProject) is all the cleanup there is; the row goes back
// to PROVISIONING under the same project id and the build runs as a create
// does. Everything that can refuse runs before the row changes, so a refusal
// leaves the project FAILED as it was.
func (s *ProvisioningService) rebuildSingleHostProject(ctx context.Context, inst *domain.DatabaseInstance, actorID string, req domain.ProvisioningRequest) (*admittedProject, error) {
	start := time.Now()
	orgPlan, err := s.orgTier(ctx, inst.OrgID)
	if err != nil {
		return nil, err
	}
	tier, err := s.databaseTier(ctx, &req, orgPlan)
	if err != nil {
		return nil, fmt.Errorf("%w (%v)", ErrDatabaseRequestInvalid, err)
	}
	prov, major, err := s.admitDatabase(ctx, &req, orgPlan, tier, inst.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := s.clearRetryBackups(ctx, inst); err != nil {
		return nil, err
	}
	if err := s.retryAttempts.RecordRetryAttempt(ctx, inst.ProjectID, s.retryNow()); err != nil {
		return nil, fmt.Errorf("record the retry attempt: %w", err)
	}
	if err := s.auditRetryRequest(ctx, inst, actorID); err != nil {
		return nil, err
	}
	applyDatabaseChoices(inst, req, tier, major)
	inst.Tier = orgPlan
	// A failed project holds nothing, so recording the plan's size passes; the write below then admits the move
	// out of FAILED at that size and not at the plan the project was first created under.
	putBack, err := s.reserveResize(ctx, inst, tier, tier.StorageSize)
	if err != nil {
		s.auditRetryRefused(ctx, &retryRun{inst: inst, actorID: actorID})
		return nil, err
	}
	inst.Status = string(domain.StatusProvisioning)
	inst.CurrentStage = domain.StageValidating
	inst.CurrentStep = ""
	inst.FailureReason, inst.FailureStage, inst.FailureStep, inst.RollbackLog = "", "", "", ""
	if err := s.store.UpdateIfStatus(inst, string(domain.StageFailed)); err != nil {
		putBack()
		s.auditRetryRefused(ctx, &retryRun{inst: inst, actorID: actorID})
		return nil, err
	}
	req.ProjectName = inst.ProjectID
	return &admittedProject{svc: s, start: start, inst: inst, req: req, prov: prov, tier: tier, fail: s.handleProvisionFailure}, nil
}
