package service

import (
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// markProjectRestoring stamps the not-yet-proved state a restore registers
// its target in. The row exists (so DELETE and the busy checks can see it)
// but no caller may treat it as a working project.
func markProjectRestoring(inst *domain.DatabaseInstance) {
	markProjectActive(inst)
	inst.Status = string(domain.StatusRestoring)
	inst.CurrentStage = domain.StatusRestoring
	// DELETE is an abandoned restore's only way out; protection starts at ACTIVE.
	inst.DeletionProtection = nil
}

// markProjectActive stamps the terminal provisioning state onto the row.
func markProjectActive(inst *domain.DatabaseInstance) {
	inst.Status = string(domain.StatusActive)
	inst.CurrentStage = domain.StageCompleted
	inst.CurrentStep = ""
	if inst.DeletionProtection == nil {
		inst.DeletionProtection = boolPtr(true)
	}
	if inst.PoolerEnabled == nil {
		inst.PoolerEnabled = boolPtr(false)
	}
	now := &domain.FlexTime{Time: time.Now()}
	if inst.CreatedAt == nil {
		inst.CreatedAt = now
	}
	inst.UpdatedAt = now
	inst.LastHealthCheck = now
}
