package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// moveServiceBackupsSQL takes every service backup out of a container and records it as retained, in one
// statement, so no row is ever in neither table or in both. $2 is how many seconds the record stays; the
// container row is already locked by the caller, so no backup can be added between the move and the delete.
const moveServiceBackupsSQL = `WITH moved AS (
	DELETE FROM service_backups WHERE container_id = $1
	RETURNING id, container_id, kind, service_id, type, status, size_bytes, location, taken_at)
INSERT INTO retained_service_backups (id, container_id, org_id, container_name, kind, service_id, type, status, size_bytes, location, taken_at, deleted_at, retained_until)
SELECT m.id, m.container_id, p.org_id, p.name, m.kind, m.service_id, m.type, m.status, m.size_bytes, m.location, m.taken_at, now(), LEAST(now() + $2 * interval '1 second', account_deletion_deadline(p.org_id))
FROM moved m JOIN projects p ON p.id = m.container_id`

// retainSeconds is how long a choice keeps the moved backups: the retention period, or none at all, which
// leaves them due for the purge at once. The records are never dropped here, because that would orphan
// the objects they point at.
func retainSeconds(choice storage.BackupChoice) float64 {
	if choice == storage.DeleteBackups {
		return 0
	}
	return storage.RetainedServiceBackupPeriod.Seconds()
}

// retainServiceBackups moves a container's service backups to the retained table, inside the delete's transaction.
func (w *projectWriter) retainServiceBackups(ctx context.Context, containerID string, choice storage.BackupChoice) error {
	if _, err := w.tx.ExecContext(ctx, moveServiceBackupsSQL, containerID, retainSeconds(choice)); err != nil {
		return fmt.Errorf(whatFailed, "retain the service backups of a project container", err)
	}
	return nil
}

// DueRetainedServiceBackups lists up to limit retained backups whose retention has ended and whose retry
// time has come, oldest first. Both are judged by the database clock, as the delete that wrote them was.
func (s *Store) DueRetainedServiceBackups(ctx context.Context, limit int) ([]storage.RetainedServiceBackup, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, container_id, org_id, container_name, kind, service_id, type, status, size_bytes, location, taken_at, deleted_at, retained_until, attempts, last_error
		FROM retained_service_backups WHERE retained_until <= now() AND (next_attempt_at IS NULL OR next_attempt_at <= now()) ORDER BY retained_until, id LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list due retained service backups: %w", err)
	}
	defer rows.Close()
	var due []storage.RetainedServiceBackup
	for rows.Next() {
		var b storage.RetainedServiceBackup
		if err := rows.Scan(&b.ID, &b.ContainerID, &b.OrgID, &b.ContainerName, &b.Kind, &b.ServiceID, &b.Type, &b.Status, &b.SizeBytes, &b.Location, &b.TakenAt, &b.DeletedAt, &b.RetainedUntil, &b.Attempts, &b.LastError); err != nil {
			return nil, fmt.Errorf("scan a retained service backup: %w", err)
		}
		due = append(due, b)
	}
	return due, rows.Err()
}

// DeleteRetainedServiceBackup removes one record once its stored object is gone. A record whose retention
// has not ended is left, so a purge can never drop one early; one already gone is not an error.
func (s *Store) DeleteRetainedServiceBackup(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM retained_service_backups WHERE id = $1 AND retained_until <= now()`, id); err != nil {
		return fmt.Errorf("delete retained service backup %s: %w", id, err)
	}
	return nil
}

// RecordRetainedServiceBackupFailure counts a failed purge and holds the record back for wait, counted on the database clock like the due check.
func (s *Store) RecordRetainedServiceBackupFailure(ctx context.Context, id, reason string, wait time.Duration) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE retained_service_backups SET attempts = attempts + 1, last_error = $2, next_attempt_at = now() + $3 * interval '1 second' WHERE id = $1`, id, reason, wait.Seconds()); err != nil {
		return fmt.Errorf("record the failed purge of retained service backup %s: %w", id, err)
	}
	return nil
}

// StuckRetainedServiceBackups counts the records that have failed at least minAttempts times.
func (s *Store) StuckRetainedServiceBackups(ctx context.Context, minAttempts int) (int, error) {
	var stuck int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM retained_service_backups WHERE attempts >= $1`, minAttempts).Scan(&stuck); err != nil {
		return 0, fmt.Errorf("count the retained service backups that keep failing: %w", err)
	}
	return stuck, nil
}

var _ storage.RetainedServiceBackupStore = (*Store)(nil)
