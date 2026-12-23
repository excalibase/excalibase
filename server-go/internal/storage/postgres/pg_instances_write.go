package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// update writes the row. expectedStatus empty means "any status the door
// allows"; a non-empty one additionally pins the write to that status. then
// runs in the same transaction once the row is written.
func (s *Store) update(inst *domain.DatabaseInstance, expectedStatus string, then ...func(*sql.Tx) error) error {
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin project update: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	if err := guardDeletionWrite(ctx, tx, inst); err != nil {
		return err
	}
	// With the plan budget on, the growth the change causes is admitted under the org lock first:
	// a paused database that resumes takes its CPU and memory back.
	if s.budget.Active(ctx) {
		orgID, err := projectOrg(tx, inst.ProjectID)
		if err != nil {
			return err
		}
		if err := s.admitStatusChange(ctx, tx, orgID, inst); err != nil {
			return err
		}
	}
	if err := updateInstance(tx, inst, expectedStatus); err != nil {
		return err
	}
	for _, step := range then {
		if err := step(tx); err != nil {
			return err
		}
	}
	if err := mirrorContainer(tx, inst.ProjectID); err != nil {
		return err
	}
	return tx.Commit()
}
