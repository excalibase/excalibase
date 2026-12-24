package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	recordRevokedAPIKeySQL = `INSERT INTO revoked_api_keys (project_id, key_id, revoked_at) VALUES ($1, $2, $3)
		ON CONFLICT (project_id, key_id) DO UPDATE SET revoked_at = GREATEST(revoked_api_keys.revoked_at, EXCLUDED.revoked_at)`
	revokedAPIKeysSQL      = `SELECT project_id, key_id, revoked_at FROM revoked_api_keys WHERE revoked_at >= $1 ORDER BY project_id, key_id`
	sweepRevokedAPIKeysSQL = `DELETE FROM revoked_api_keys WHERE revoked_at < $1`
)

// RecordRevokedAPIKey puts a revoked key on the list (EXC-1221).
func (s *Store) RecordRevokedAPIKey(ctx context.Context, row domain.RevokedAPIKey) error {
	if row.ProjectID == "" || row.KeyID <= 0 || row.RevokedAt.IsZero() {
		return errors.New("a revoked key needs its project, key and time")
	}
	_, err := s.db.ExecContext(ctx, recordRevokedAPIKeySQL, row.ProjectID, row.KeyID, row.RevokedAt.UTC())
	return err
}

// RevokedAPIKeys lists the keys revoked at or after since.
func (s *Store) RevokedAPIKeys(ctx context.Context, since time.Time) ([]domain.RevokedAPIKey, error) {
	rows, err := s.db.QueryContext(ctx, revokedAPIKeysSQL, since.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	listed := []domain.RevokedAPIKey{}
	for rows.Next() {
		var row domain.RevokedAPIKey
		if err := rows.Scan(&row.ProjectID, &row.KeyID, &row.RevokedAt); err != nil {
			return nil, err
		}
		row.RevokedAt = row.RevokedAt.UTC()
		listed = append(listed, row)
	}
	return listed, rows.Err()
}

// SweepRevokedAPIKeys drops the rows no living token needs.
func (s *Store) SweepRevokedAPIKeys(ctx context.Context, before time.Time) error {
	_, err := s.db.ExecContext(ctx, sweepRevokedAPIKeysSQL, before.UTC())
	return err
}
