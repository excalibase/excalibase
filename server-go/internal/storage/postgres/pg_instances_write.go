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
	var sampled string
	if s.budget.Active(ctx) {
		if sampled, err = s.admitUpdate(ctx, tx, inst, expectedStatus); err != nil {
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
	if sampled != "" {
		s.sampleInStep(ctx, tx, sampled)
	}
	return tx.Commit()
}

// admitUpdate admits the growth of an update under the org lock. It names the org when the write changes the status and
// the org is to be sampled after it.
func (s *Store) admitUpdate(ctx context.Context, tx *sql.Tx, inst *domain.DatabaseInstance, expectedStatus string) (sampled string, err error) {
	orgID, err := projectOrg(tx, inst.ProjectID)
	if err != nil {
		return "", err
	}
	samples := s.samplesSteps(ctx, orgID)
	if samples {
		if err := lockOrgProjectSlots(ctx, tx, orgID); err != nil {
			return "", fmt.Errorf("lock the org before a project update: %w", err)
		}
	}
	if err := s.admitStatusChange(ctx, tx, orgID, inst); err != nil || !samples {
		return "", err
	}
	status := expectedStatus
	if status == "" {
		if err := tx.QueryRowContext(ctx, `SELECT status FROM database_instances WHERE project_id = $1`, inst.ProjectID).Scan(&status); err != nil {
			return "", fmt.Errorf("read the status before a project update: %w", err)
		}
	}
	if status == inst.Status {
		return "", nil
	}
	return orgID, nil
}
