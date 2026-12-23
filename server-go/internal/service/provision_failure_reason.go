package service

import (
	"errors"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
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
		log.Printf("INFO: create refused at %s (%s): %v", stage, step, err)
		reason = ours
	}
	return stage, step, reason
}

// ownRefusal is the sentence a failed create records when the platform itself turned it away, so that it
// reaches the customer bare; "" for any other failure.
func ownRefusal(err error) string {
	switch {
	case errors.Is(err, storagebudget.ErrExceeded), errors.Is(err, ErrNotEnoughCapacity):
		return domain.MsgNoRoomForDatabase
	case errors.Is(err, storagebudget.ErrCountFailed):
		return storagebudget.ErrCountFailed.Error()
	}
	return ""
}
