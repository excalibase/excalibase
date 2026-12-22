package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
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
	previousDisk, failedStatus := inst.StorageSize, inst.Status
	applyDatabaseChoices(inst, req, tier, major)
	inst.Tier = orgPlan
	// A failed project holds nothing, so recording the plan's size passes; the write below then admits the move
	// out of FAILED at that size and not at the plan the project was first created under.
	putBack, err := s.reserveResize(ctx, inst, tier, tier.StorageSize)
	if err != nil {
		s.auditRetryRefused(ctx, &retryRun{inst: inst, actorID: actorID})
		return nil, err
	}
	putDiskBack, err := s.recordRetryDisk(ctx, inst, tier.StorageSize, previousDisk, failedStatus)
	if err != nil {
		putBack()
		s.auditRetryRefused(ctx, &retryRun{inst: inst, actorID: actorID})
		return nil, err
	}
	inst.Status = string(domain.StatusProvisioning)
	inst.CurrentStage = domain.StageValidating
	inst.CurrentStep = ""
	inst.FailureReason, inst.FailureStage, inst.FailureStep, inst.RollbackLog = "", "", "", ""
	// A failed project holds no project slot, so the retry takes one and needs a free one.
	limit, err := s.orgProjectLimit(ctx, orgPlan)
	if err == nil {
		err = s.store.UpdateIfStatusWithinOrgLimit(inst, string(domain.StageFailed), limit)
	}
	if err != nil {
		putDiskBack()
		putBack()
		s.auditRetryRefused(ctx, &retryRun{inst: inst, actorID: actorID})
		return nil, s.slotRefusal(err, inst.OrgID, limit, orgPlan)
	}
	req.ProjectName = inst.ProjectID
	return &admittedProject{svc: s, start: start, inst: inst, req: req, prov: prov, tier: tier, fail: s.handleProvisionFailure}, nil
}

// recordRetryDisk records the disk the plan gives the rebuild on the FAILED row, which is what the budget
// counts for the project's disk, and returns the call that records the old one again if the retry is refused.
func (s *ProvisioningService) recordRetryDisk(ctx context.Context, inst *domain.DatabaseInstance, size, previous, status string) (func(), error) {
	recorder, ok := s.store.(storage.ProjectDiskStore)
	if !ok {
		return nil, errors.New("the project store cannot record the disk size")
	}
	if err := recorder.UpdateStorageSizeIfStatus(inst.ProjectID, size, status); err != nil {
		return nil, fmt.Errorf("record the disk: %w", err)
	}
	return func() {
		if err := recorder.UpdateStorageSizeIfStatus(inst.ProjectID, previous, status); err != nil {
			log.Printf("ERROR: put back the recorded disk of %s: %v", inst.ProjectID, err)
		}
	}, nil
}
