package service

import (
	"context"
	"errors"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

// provisionFailureOf is where a create failed and why, as the row records it.
func provisionFailureOf(err error, pc *provisioner.ProvisionContext) (domain.ProvisioningStage, string, string) {
	stage, step, reason := pc.Stage(), pc.Step(), err.Error()
	var se *provisioner.StageError
	if errors.As(err, &se) {
		stage, step = se.Stage, se.Step
		if unwrapped := errors.Unwrap(err); unwrapped != nil {
			reason = unwrapped.Error()
		}
	}
	if ours := ownRefusal(err); ours != "" {
		log.Printf("INFO: create stopped at %s (%s): %v", stage, step, err)
		reason = ours
	}
	return stage, step, reason
}

// ownRefusal is the sentence a failed create records when the platform itself turned it away, so that it
// reaches the customer bare; "" for any other failure.
func ownRefusal(err error) string {
	switch {
	case errors.Is(err, storagebudget.ErrExceeded), errors.Is(err, ErrNotEnoughCapacity), errors.Is(err, k8s.ErrNoVolumeRoom):
		return domain.MsgNoRoomForDatabase
	case errors.Is(err, storagebudget.ErrCountFailed), errors.Is(err, storagebudget.ErrBudgetBusy):
		return domain.MsgSpaceUncheckedForDatabase
	}
	// The platform's own sentence for a database that did not start (EXC-1288); the cause stays in the log.
	for _, why := range domain.DatabaseStartFailures {
		if errors.Is(err, why) {
			return why.Error()
		}
	}
	return ""
}

// handleContainerAddFailure is handleProvisionFailure for a database added beside another.
func (s *ProvisioningService) handleContainerAddFailure(ctx context.Context, inst *domain.DatabaseInstance,
	req domain.ProvisioningRequest, err error, pc *provisioner.ProvisionContext) *domain.ProvisioningResponse {
	resp := s.handleProvisionFailure(ctx, inst, req, err, pc)
	resp.FailureReason = domain.ForAddedDatabase(resp.FailureReason)
	return resp
}
