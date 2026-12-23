package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// noExpectedStatusFormat refuses a guarded write that names no status to be guarded by.
const noExpectedStatusFormat = "%w: no expected status given for %s"

// StartDatabaseAdd records a project as building its database. See storage.ProjectDatabaseStore. The plan room,
// the project slot and the row go in one transaction, so a run cut off here leaves the project as it was.
//
// The locks are taken in the order a create takes them: the org's slots, then its budget, then the row.
func (s *Store) StartDatabaseAdd(inst *domain.DatabaseInstance, from string, maxProjects int) error {
	if from == "" {
		return fmt.Errorf(noExpectedStatusFormat, storage.ErrProjectStatusChanged, inst.ProjectID)
	}
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin database add: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	if err := guardDeletionWrite(ctx, tx, inst); err != nil {
		return err
	}
	admitSlot := func() error { return nil }
	if from == string(domain.StageFailed) {
		if admitSlot, err = s.reopenForAdd(ctx, tx, inst, maxProjects); err != nil {
			return err
		}
		from = string(domain.StatusActive)
	}
	if err := s.recordChoices(ctx, tx, inst, from); err != nil {
		return err
	}
	if err := updateInstance(tx, inst, from); err != nil {
		return err
	}
	if err := mirrorContainer(tx, inst.ProjectID); err != nil {
		return err
	}
	if err := admitSlot(); err != nil {
		return err
	}
	return tx.Commit()
}

// reopenForAdd turns a failed project into one without a database, inside the caller's transaction. A FAILED
// project holds no project slot (EXC-1096) and the reopened one does, so with a limit the slots are counted
// under the org's lock before the change, and the answer checks them again once the row is written.
func (s *Store) reopenForAdd(ctx context.Context, tx *sql.Tx, inst *domain.DatabaseInstance, maxProjects int) (func() error, error) {
	orgID, err := projectOrg(tx, inst.ProjectID)
	if err != nil {
		return nil, err
	}
	admit := func() error { return nil }
	if maxProjects > 0 {
		if _, err := tx.ExecContext(ctx, orgSlotLockSQL, orgProjectLimitLockSpace, orgID); err != nil {
			return nil, fmt.Errorf(lockSlotsFormat, err)
		}
		before, err := countOrgProjectSlots(tx, orgID, inst.ProjectID)
		if err != nil {
			return nil, err
		}
		admit = func() error { return admitSlotRaise(tx, orgID, inst.ProjectID, before, maxProjects) }
	}
	if s.budget.Active(ctx) {
		if _, err := tx.ExecContext(ctx, orgSlotLockSQL, planbudget.OrgLockSpace, orgID); err != nil {
			return nil, fmt.Errorf("lock org budget: %w", err)
		}
	}
	res, err := reopenFailedRow(tx, inst.ProjectID, inst.Tier)
	if err != nil {
		return nil, err
	}
	return admit, s.explainReopenRefused(res, inst.ProjectID)
}
