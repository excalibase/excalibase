package postgres

import (
	"context"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// The held files of a removed database are a COMPLETED record whose location is not an object (the files are named by the database
// id). The insert skips a database whose files are already held, so a retried removal leaves one record.
const holdFilesSQL = `INSERT INTO retained_service_backups (id, container_id, org_id, container_name, kind, service_id, type, status, size_bytes, location, taken_at, deleted_at, retained_until)
		SELECT $1, p.id, p.org_id, p.name, $4, d.project_id, $5, 'COMPLETED', 0, $7, now(), now(), LEAST(now() + $6 * interval '1 second', account_deletion_deadline(p.org_id))
		FROM database_instances d JOIN projects p ON p.id = d.container_id WHERE d.project_id = $3 AND p.id = $2
		AND NOT EXISTS (SELECT 1 FROM retained_service_backups r WHERE r.kind = $4 AND r.service_id = $3 AND r.retained_until > now())`

const heldFilesExistSQL = `SELECT EXISTS (SELECT 1 FROM retained_service_backups WHERE kind = $1 AND service_id = $2 AND retained_until > now())`

// HoldServiceFiles records the files of a database still in its container as held.
func (s *Store) HoldServiceFiles(ctx context.Context, start storage.HeldServiceBackupStart) error {
	res, err := s.db.ExecContext(ctx, holdFilesSQL, start.ID, start.ContainerID, start.ServiceID, start.Kind, start.Type,
		storage.RetainedServiceBackupPeriod.Seconds(), start.Location)
	if err != nil {
		return fmt.Errorf("hold the files of %s: %w", start.ServiceID, err)
	}
	if affected, err := res.RowsAffected(); err != nil || affected > 0 {
		return err
	}
	var held bool
	if err := s.db.QueryRowContext(ctx, heldFilesExistSQL, start.Kind, start.ServiceID).Scan(&held); err != nil {
		return fmt.Errorf("look for held files of %s: %w", start.ServiceID, err)
	}
	if held {
		return nil
	}
	return fmt.Errorf("hold the files of %s: %w", start.ServiceID, storage.ErrHeldBackupServiceGone)
}

var _ storage.HeldFilesWriter = (*Store)(nil)
