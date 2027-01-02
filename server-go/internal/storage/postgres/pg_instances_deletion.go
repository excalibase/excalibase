package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/lib/pq"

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
	var recorded, replica, protected bool
	var lastMoved time.Time
	err = tx.QueryRow(`
		SELECT status, deletion_delete_backups, COALESCE(updated_at, created_at, to_timestamp(0)), kind = 'READ_REPLICA', COALESCE(org_id, ''),
		       COALESCE(deletion_protection, false)
		FROM database_instances WHERE project_id = $1 FOR UPDATE`,
		projectID).Scan(&status, &recorded, &lastMoved, &replica, &orgID, &protected)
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
	if err := storage.CheckNotProtected(projectID, status, protected); err != nil {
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

var _ storage.DeletionRequestRecorder = (*Store)(nil)

// RecordDeletionRequest writes the request alone, so protection turned on since the row was read stays on and refuses
// it. See storage.DeletionRequestRecorder.
func (s *Store) RecordDeletionRequest(inst *domain.DatabaseInstance) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin deletion request: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	if err := refuseProtectedRow(context.Background(), tx, inst.ProjectID); err != nil {
		return err
	}
	res, err := tx.Exec(`
		UPDATE database_instances
		SET deletion_scheduled_at = $2, deletion_delete_backups = $3, pause_backup_id = $4, pause_backup_at = $5
		WHERE project_id = $1 AND status = $6 AND status <> ALL($7)`,
		inst.ProjectID, inst.DeletionScheduledAt, inst.DeletionDeleteBackups, inst.PauseBackupID,
		flexTimePtr(inst.PauseBackupAt), inst.Status, pq.Array(deletionStatuses))
	if err != nil {
		return fmt.Errorf("record deletion request: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return explainRefusedUpdate(tx, inst.ProjectID, inst.Status)
	}
	if err := mirrorContainer(tx, inst.ProjectID); err != nil {
		return err
	}
	return tx.Commit()
}

var _ storage.DeletionProtectionWriter = (*Store)(nil)

// WriteDeletionProtection writes its own column alone, so a deletion recorded since the row was read stays recorded.
// Turning it on is refused once a deletion is recorded, also when the status is still the one that was read: the
// deletion's next write would take it off again. See storage.DeletionProtectionWriter.
func (s *Store) WriteDeletionProtection(projectID string, enabled bool, expected string) error {
	res, err := s.db.Exec(`
		UPDATE database_instances SET deletion_protection = $2, updated_at = NOW()
		WHERE project_id = $1 AND status = $3 AND status <> ALL($4) AND NOT ($2 AND (status = 'PENDING_DELETION' OR status IN ('PAUSING', 'PAUSED')
	AND COALESCE(pause_reason, '') = 'deletion' AND deletion_scheduled_at IS NOT NULL))`,
		projectID, enabled, expected, pq.Array(deletionStatuses))
	if err != nil {
		return fmt.Errorf("switch the deletion protection: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return s.explainRefusedProtection(projectID, enabled, expected)
	}
	return nil
}

// deletionStandsSQL says that the project is scheduled for deletion, or stopped or being stopped for it.
const deletionStandsSQL = `(status = 'PENDING_DELETION' OR status IN ('PAUSING', 'PAUSED')
	AND COALESCE(pause_reason, '') = '` + pauseReasonDeletion + `' AND deletion_scheduled_at IS NOT NULL)`

const deletionStandsOfSQL = `SELECT (status = 'PENDING_DELETION' OR status IN ('PAUSING', 'PAUSED')
	AND COALESCE(pause_reason, '') = 'deletion' AND deletion_scheduled_at IS NOT NULL) FROM database_instances WHERE project_id = $1 AND status = $2`

func (s *Store) explainRefusedProtection(projectID string, enabled bool, expected string) error {
	var stands bool
	err := s.db.QueryRow(deletionStandsOfSQL, projectID, expected).Scan(&stands)
	if err == nil && enabled && stands {
		return fmt.Errorf("%w: the deletion of %s has begun", storage.ErrProjectStatusChanged, projectID)
	}
	return s.explainRefusedUpdate(projectID, expected)
}

// refuseProtectedRow locks the row and refuses a deletion of a protected project that is not scheduled yet. The lock
// makes the two clicks one after the other: either the protection stands and is seen here, or its write finds another
// status.
func refuseProtectedRow(ctx context.Context, tx *sql.Tx, projectID string) error {
	var status string
	var protected bool
	err := tx.QueryRowContext(ctx, `
		SELECT status, COALESCE(deletion_protection, false) FROM database_instances WHERE project_id = $1 FOR UPDATE`,
		projectID).Scan(&status, &protected)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // the write that follows says so
	}
	if err != nil {
		return fmt.Errorf("read the protection of %s: %w", projectID, err)
	}
	if status == string(domain.StatusPendingDeletion) {
		return nil
	}
	return storage.CheckNotProtected(projectID, status, protected)
}
