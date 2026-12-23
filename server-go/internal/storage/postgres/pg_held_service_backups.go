package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// The held backups of a removed service go straight to the retained table: the record names the container in
// plain text with no key, so it never holds a legacy container back when its last database goes.
const (
	beginHeldBackupSQL = `INSERT INTO retained_service_backups (id, container_id, org_id, container_name, kind, service_id, type, status, size_bytes, location, taken_at, deleted_at, retained_until)
		SELECT $1, p.id, p.org_id, p.name, $4, $8::text, $5, 'RUNNING', 0, $6, now(), now(), LEAST(now() + $7 * interval '1 second', account_deletion_deadline(p.org_id))
		FROM database_instances d JOIN projects p ON p.id = d.container_id WHERE d.project_id = $3 AND p.id = $2`
	finishHeldBackupSQL = `UPDATE retained_service_backups SET status = 'COMPLETED', size_bytes = $2 WHERE id = $1 AND status = 'RUNNING'`
	failHeldBackupSQL   = `UPDATE retained_service_backups SET status = 'FAILED', last_error = $2 WHERE id = $1 AND status = 'RUNNING'`
	settleHeldBackupSQL = `UPDATE retained_service_backups SET status = 'FAILED', last_error = 'interrupted before it finished' WHERE kind = $1 AND service_id = $2 AND status = 'RUNNING'`
	heldCompletedSQL    = `SELECT EXISTS (SELECT 1 FROM retained_service_backups WHERE kind = $1 AND service_id = $2 AND retained_until > now() AND (status = 'COMPLETED' OR (status = 'FAILED' AND (last_error LIKE 'final: %' OR last_error LIKE 'skipped: %'))))`
)

// SettleHeldServiceBackups fails the service's interrupted held backups and says whether one completed. Only one
// removal of a database runs at a time (the lifecycle lease), so a RUNNING one found here is from a removal that stopped.
func (s *Store) SettleHeldServiceBackups(ctx context.Context, kind, serviceID string) (bool, error) {
	if _, err := s.db.ExecContext(ctx, settleHeldBackupSQL, kind, serviceID); err != nil {
		return false, fmt.Errorf("settle the held backups of %s %s: %w", kind, serviceID, err)
	}
	var completed bool
	if err := s.db.QueryRowContext(ctx, heldCompletedSQL, kind, serviceID).Scan(&completed); err != nil {
		return false, fmt.Errorf("look for a completed held backup of %s %s: %w", kind, serviceID, err)
	}
	return completed, nil
}

// BeginHeldServiceBackup records a RUNNING held backup of a service of a database still in the container.
func (s *Store) BeginHeldServiceBackup(ctx context.Context, start storage.HeldServiceBackupStart) error {
	databaseID := start.DatabaseID
	if databaseID == "" {
		databaseID = start.ServiceID
	}
	res, err := s.db.ExecContext(ctx, beginHeldBackupSQL, start.ID, start.ContainerID, databaseID, start.Kind, start.Type,
		start.Location, storage.RetainedServiceBackupPeriod.Seconds(), start.ServiceID)
	if err != nil {
		return fmt.Errorf("record held backup %s: %w", start.ID, err)
	}
	return heldRowChanged(res, storage.ErrHeldBackupServiceGone, "record held backup "+start.ID)
}

// heldRowChanged is nil when the statement changed a row, and none otherwise.
func heldRowChanged(res sql.Result, none error, what string) error {
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf(whatFailed, what, err)
	}
	if affected == 0 {
		return fmt.Errorf(whatFailed, what, none)
	}
	return nil
}

// FinishHeldServiceBackup marks a RUNNING held backup COMPLETED.
func (s *Store) FinishHeldServiceBackup(ctx context.Context, id string, sizeBytes int64) error {
	return s.endHeldBackup(ctx, "finish held backup "+id, finishHeldBackupSQL, id, sizeBytes)
}

// FailHeldServiceBackup marks a RUNNING held backup FAILED.
func (s *Store) FailHeldServiceBackup(ctx context.Context, id, reason string) error {
	return s.endHeldBackup(ctx, "fail held backup "+id, failHeldBackupSQL, id, reason)
}

func (s *Store) endHeldBackup(ctx context.Context, what, statement string, args ...any) error {
	res, err := s.db.ExecContext(ctx, statement, args...)
	if err != nil {
		return fmt.Errorf(whatFailed, what, err)
	}
	return heldRowChanged(res, storage.ErrHeldBackupNotRunning, what)
}

var _ storage.HeldServiceBackupWriter = (*Store)(nil)
