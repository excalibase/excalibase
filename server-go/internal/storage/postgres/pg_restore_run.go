package postgres

import (
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// updateInstance is the general update on either the store's pool or an open
// transaction, so a write admitted under the org lock lands inside it.
func updateInstance(q execQuerier, inst *domain.DatabaseInstance, expectedStatus string) error {
	return updateInstanceHeld(q, inst, expectedStatus, restoreHold{})
}

// restoreHold is what a restore's row still has to say for a write of its run
// to land; the zero value asks nothing.
type restoreHold struct{ step, rollbackLog string }

// UpdateRestoreRun persists only while the run still owns the row. See
// storage.InstanceStore.
func (s *Store) UpdateRestoreRun(inst *domain.DatabaseInstance, step, rollbackLog string) error {
	err := updateInstanceHeld(s.db, inst, string(domain.StatusRestoring), restoreHold{step: step, rollbackLog: rollbackLog})
	// A row still RESTORING that another run wrote reads as not found above.
	if errors.Is(err, storage.ErrProjectNotFound) {
		return fmt.Errorf("%w: %s is no longer this restore's", storage.ErrProjectStatusChanged, inst.ProjectID)
	}
	return err
}
