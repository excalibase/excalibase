package service

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// The ways a restore leaves its project stopped.

// stopAsItWas leaves stopped a project that had no database to back up.
func (r *InPlaceRestore) stopAsItWas(inst *domain.DatabaseInstance, cause error) error {
	reason := RestoreStoppedReason
	// The backup an earlier failure named is still the way back.
	if inst.CurrentStep == domain.RestoreStepRestoreStopped && inst.FailureReason != "" {
		reason = inst.FailureReason
	}
	stopped := r.stop(inst, reason, cause)
	// A refused target: its words say what can be restored.
	var refused *RestoreTargetError
	if errors.As(cause, &refused) {
		return &InPlaceRestoreError{Public: refused.Message, Cause: cause}
	}
	return stopped
}

// stopNotPutBack leaves the project stopped, naming the backup that holds its
// data from before the restore.
func (r *InPlaceRestore) stopNotPutBack(inst *domain.DatabaseInstance, safety *safetyBackup, kept string, cause error) error {
	return r.stop(inst, withCheckedCopy(fmt.Sprintf(RestoreNotPutBackFormat, safety.id), kept), cause)
}

// stopClosed leaves stopped a project whose database could not be opened
// again, and tells staff at once.
func (r *InPlaceRestore) stopClosed(ctx context.Context, inst *domain.DatabaseInstance, cause error) error {
	if r.alerter != nil {
		r.alerter.DatabaseUnopened(context.WithoutCancel(ctx), inst.ProjectID)
	}
	return r.stop(inst, RestoreWritesStillStopped, cause)
}

// stop leaves the project stopped with reason, which is also what is said.
func (r *InPlaceRestore) stop(inst *domain.DatabaseInstance, reason string, cause error) error {
	if err := r.closeAs(inst.ProjectID, domain.StatusRestoring, domain.RestoreStepRestoreStopped, reason); err != nil {
		log.Printf("in-place restore %s: record failure: %v", inst.ProjectID, err)
	}
	return &InPlaceRestoreError{Public: reason, Cause: cause}
}
