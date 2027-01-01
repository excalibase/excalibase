package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// BeginDeletion claims the project for teardown in one conditional write. See
// storage.InstanceStore.
func (s *Store) BeginDeletion(projectID string, deleteBackups *bool) (bool, error) {
	return s.beginDeletion(projectID, deleteBackups, nil)
}

// BeginDeletionIfStatus is BeginDeletion that claims the row only while its status, read under the row lock, is
// one of allowed; any other status is ErrProjectStatusChanged and nothing is written.
func (s *Store) BeginDeletionIfStatus(projectID string, deleteBackups *bool, allowed ...string) (bool, error) {
	return s.beginDeletion(projectID, deleteBackups, allowed)
}

func (s *Store) beginDeletion(projectID string, deleteBackups *bool, allowed []string) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, fmt.Errorf("begin deletion claim: %w", err)
	}
	defer tx.Rollback()
	ctx := context.Background()
	samples := s.budget.Observes(ctx)
	if err := lockOrgOfDatabase(ctx, tx, projectID); err != nil {
		return false, fmt.Errorf("lock the org before a deletion claim: %w", err)
	}
	var status, orgID string
	var recorded, replica bool
	var lastMoved time.Time
	err = tx.QueryRow(`
		SELECT status, deletion_delete_backups, COALESCE(updated_at, created_at, to_timestamp(0)), kind = 'READ_REPLICA', COALESCE(org_id, '')
		FROM database_instances WHERE project_id = $1 FOR UPDATE`,
		projectID).Scan(&status, &recorded, &lastMoved, &replica, &orgID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, storage.ErrProjectNotFound
	}
	if err != nil {
		return false, fmt.Errorf("lock project row: %w", err)
	}
	if len(allowed) > 0 && !slices.Contains(allowed, status) {
		return false, fmt.Errorf("%w: %s is %s", storage.ErrProjectStatusChanged, projectID, status)
	}
	if err := storage.CheckNotBuilding(projectID, status, replica, lastMoved, time.Now()); err != nil {
		return false, err
	}
	if err := refuseDeletionClaim(tx, projectID); err != nil {
		return false, err
	}

	effective, err := effectiveBackupIntent(projectID, status, recorded, deleteBackups)
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(`
		UPDATE database_instances
		SET pause_attempts = CASE WHEN status = $2 AND deletion_error = '' THEN pause_attempts + 1 ELSE 0 END,
		    status = $2, current_stage = $2, deletion_step = '', deletion_error = '', deletion_held_by = '',
		    deletion_delete_backups = $3, deletion_due_at = LEAST(deletion_due_at, NOW()), updated_at = NOW()
		WHERE project_id = $1`,
		projectID, string(domain.StatusDeleting), effective); err != nil {
		return false, fmt.Errorf("claim project for deletion: %w", err)
	}
	if err := mirrorContainer(tx, projectID); err != nil {
		return false, err
	}
	if samples && orgID != "" && status != string(domain.StatusDeleting) {
		s.sampleStepOrLater(ctx, tx, orgID)
	}
	return effective, tx.Commit()
}
