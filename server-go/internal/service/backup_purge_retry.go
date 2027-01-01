package service

import (
	"context"
	"errors"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// requireBackupsPendingDelete admits only a teardown whose confirmed backup purge is still to be done.
func requireBackupsPendingDelete(_, status string) error {
	if status != string(domain.StatusBackupsPendingDelete) {
		return ErrBackupsNotPendingDelete
	}
	return nil
}

// purgeUnderLease purges under the project's lease, so it never runs beside a teardown or the sweep's own retry.
func (s *ProvisioningService) purgeUnderLease(ctx context.Context, projectID string) (int, error) {
	inst, release, err := s.holdProject(ctx, projectID, OperationDeletion, requireBackupsPendingDelete)
	if err != nil {
		return 0, err
	}
	defer release()
	return s.purgePendingBackups(ctx, inst)
}

// finishOwedTeardown runs the one list of teardown steps, the row last. It takes the lease itself, so another pass
// may have finished the project in between: a row that is gone is done.
func (s *ProvisioningService) finishOwedTeardown(ctx context.Context, projectID string, opts DeprovisionOptions) error {
	err := s.DeprovisionWithOptions(ctx, projectID, opts)
	if errors.Is(err, ErrProjectNotFound) {
		return nil
	}
	return err
}
