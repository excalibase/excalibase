package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// The list is capped at 500: an org's held backups are a short list, and a runaway one must not become one response.
// Both reads filter by org_id in SQL and leave out a record whose retention has ended by the database clock:
// a purge may not have reached it yet, but it is no longer held.
const (
	listRetainedBackupsSQL = `SELECT id, container_id, org_id, container_name, kind, service_id, type, status, size_bytes, location, taken_at, deleted_at, retained_until, attempts, last_error
		FROM retained_service_backups WHERE org_id = $1 AND retained_until > now() ORDER BY deleted_at DESC, id LIMIT 500`
	getRetainedBackupSQL = `SELECT id, container_id, org_id, container_name, kind, service_id, type, status, size_bytes, location, taken_at, deleted_at, retained_until, attempts, last_error
		FROM retained_service_backups WHERE org_id = $1 AND id = $2 AND retained_until > now()`
)

func scanRetainedBackup(row rowScanner) (storage.RetainedServiceBackup, error) {
	var b storage.RetainedServiceBackup
	err := row.Scan(&b.ID, &b.ContainerID, &b.OrgID, &b.ContainerName, &b.Kind, &b.ServiceID, &b.Type, &b.Status, &b.SizeBytes, &b.Location, &b.TakenAt, &b.DeletedAt, &b.RetainedUntil, &b.Attempts, &b.LastError)
	return b, err
}

// ListRetainedServiceBackups lists the org's held backups.
func (s *Store) ListRetainedServiceBackups(ctx context.Context, orgID string) ([]storage.RetainedServiceBackup, error) {
	rows, err := s.db.QueryContext(ctx, listRetainedBackupsSQL, orgID)
	if err != nil {
		return nil, fmt.Errorf("list the held service backups of org %s: %w", orgID, err)
	}
	defer rows.Close()
	held := []storage.RetainedServiceBackup{}
	for rows.Next() {
		b, err := scanRetainedBackup(rows)
		if err != nil {
			return nil, fmt.Errorf("scan a held service backup: %w", err)
		}
		held = append(held, b)
	}
	return held, rows.Err()
}

// GetRetainedServiceBackup reads one held backup of the org.
func (s *Store) GetRetainedServiceBackup(ctx context.Context, orgID, id string) (*storage.RetainedServiceBackup, error) {
	b, err := scanRetainedBackup(s.db.QueryRowContext(ctx, getRetainedBackupSQL, orgID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, storage.ErrRetainedBackupNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read held service backup %s: %w", id, err)
	}
	return &b, nil
}

var _ storage.RetainedServiceBackupReader = (*Store)(nil)
