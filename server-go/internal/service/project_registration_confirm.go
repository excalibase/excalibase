package service

import (
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1172: a write that failed may still have been made, with only its answer lost. Undoing a build deletes
// its database, so the row is asked first.

// errActivationUnknown is a build whose ACTIVE write failed and whose row then could not say whether it landed.
// Nothing is undone: an ACTIVE project keeps its database, and one still PROVISIONING is settled by the
// recovery passes once the build gives its lease back.
var errActivationUnknown = errors.New("whether the project became active is unknown")

// confirmActivation answers nil when the write that failed with writeErr did land, writeErr when the row shows
// it did not, and errActivationUnknown when neither can be told. databaseless says whether the write was for a
// project without a database: a row that is ACTIVE the other way round was not made so by this build.
func (s *ProvisioningService) confirmActivation(inst *domain.DatabaseInstance, writeErr error, databaseless bool) error {
	// A write that changes nothing and only lands on a row still being built. It waits for a write still in
	// flight on the row, which a plain read would not see.
	fenceErr := s.store.RecordRollbackRetry(inst.ProjectID, inst.RollbackLog, inst.FailureReason, string(domain.StatusProvisioning))
	if fenceErr == nil {
		return writeErr
	}
	row, readErr := s.store.FindByProjectID(inst.ProjectID)
	switch {
	case readErr != nil && !isProjectGone(readErr):
	case row == nil || row.Status == string(domain.StageFailed) || domain.IsDeletionStatus(row.Status),
		row.Status == string(domain.StatusActive) && row.NoDatabase != databaseless:
		// Gone, settled by a recovery pass or taken by a delete: what was built is not this project's.
		return writeErr
	case row.Status == string(domain.StatusActive):
		log.Printf("project %s is ACTIVE although its write was reported as failed: %v", inst.ProjectID, writeErr)
		return nil
	}
	log.Printf("ERROR: project %s: the outcome of its ACTIVE write is unknown, nothing is removed: %v (fence: %v, read: %v)",
		inst.ProjectID, writeErr, fenceErr, readErr)
	return fmt.Errorf(wrappedPair, errActivationUnknown, writeErr)
}

// isProjectGone reports whether an error means the project stopped being the
// caller's to work on — a teardown claimed it, or its record is already gone.
// Every in-flight pipeline treats it as a stop signal.
func isProjectGone(err error) bool {
	return errors.Is(err, storage.ErrProjectDeleting) || errors.Is(err, storage.ErrProjectNotFound)
}
