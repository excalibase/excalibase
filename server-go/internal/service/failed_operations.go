package service

import (
	"errors"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/logsafe"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
)

// EXC-1204: every operation that ends FAILED is counted once, so a failure on our side raises an alert without
// anyone reading logs. A refusal answered before the operation starts is not counted.

// customerCauses are the failures that are the customer's own choice or state. Anything else, unknown causes
// included, is the platform's.
var customerCauses = []error{
	ErrRestoreTargetInFuture, ErrRestoreTargetDeleting, ErrRestoreDiskAbovePlan, ErrRestartNotAccepted,
	orgguard.ErrOrgSuspended,
}

func failureCauseOf(err error) string {
	var limit *OrgProjectLimitError
	if errors.As(err, &limit) {
		return metrics.CauseCustomer
	}
	for _, own := range customerCauses {
		if errors.Is(err, own) {
			return metrics.CauseCustomer
		}
	}
	return metrics.CausePlatform
}

// countFailedOperation counts one failed operation and logs which project it was. An operation that stopped
// because the project was deleted, or settled by another replica, is not counted here.
func countFailedOperation(operation, projectID string, err error) {
	if err != nil && buildLostProject(err) {
		return
	}
	cause := failureCauseOf(err)
	log.Printf("operation failed: operation=%s cause=%s project=%s", operation, cause, logsafe.Value(projectID))
	metrics.OperationFailed(operation, cause)
}

// countFailedRestore counts a restore job that ended failed; a job filed by the copy route is a copy.
func countFailedRestore(j *domain.RestoreJob, err error) {
	operation := metrics.OperationRestore
	if j.Request.Copy {
		operation = metrics.OperationCopy
	}
	countFailedOperation(operation, j.SourceProjectID, err)
}

// startedChangeError marks a plan change that failed after its checks passed.
type startedChangeError struct{ err error }

func (e *startedChangeError) Error() string { return e.err.Error() }
func (e *startedChangeError) Unwrap() error { return e.err }

func started(err error) error {
	if err == nil {
		return nil
	}
	return &startedChangeError{err: err}
}

// countPlanChange counts a plan change that started and failed. A planned one is tried until its window ends and
// is counted once, when it is given up.
func countPlanChange(projectID string, choices tierChoices, err error) error {
	var failed *startedChangeError
	if choices.planned == nil && errors.As(err, &failed) {
		countFailedOperation(metrics.OperationPlanChange, projectID, err)
	}
	return err
}
