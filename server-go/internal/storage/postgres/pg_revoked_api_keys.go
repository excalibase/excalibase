package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	recordRevokedAPIKeySQL = `INSERT INTO revoked_api_keys (project_id, key_id, revoked_at) VALUES ($1, $2, $3)
		ON CONFLICT (project_id, key_id) DO UPDATE SET revoked_at = GREATEST(revoked_api_keys.revoked_at, EXCLUDED.revoked_at)
		RETURNING (xmax = 0)`
	removeRevokedAPIKeySQL = `DELETE FROM revoked_api_keys WHERE project_id = $1 AND key_id = $2 AND revoked_at = $3`
	revokedAPIKeysSQL      = `SELECT project_id, key_id, revoked_at FROM revoked_api_keys WHERE revoked_at >= $1 ORDER BY project_id, key_id`
	sweepRevokedAPIKeysSQL = `DELETE FROM revoked_api_keys WHERE revoked_at < $1`
)

// RecordRevokedAPIKey puts a revoked key on the list (EXC-1221) and says
// whether it was not there before.
func (s *Store) RecordRevokedAPIKey(ctx context.Context, row domain.RevokedAPIKey) (bool, error) {
	if row.ProjectID == "" || row.KeyID <= 0 || row.RevokedAt.IsZero() {
		return false, errors.New("a revoked key needs its project, key and time")
	}
	var added bool
	err := s.db.QueryRowContext(ctx, recordRevokedAPIKeySQL, row.ProjectID, row.KeyID, row.RevokedAt.UTC()).Scan(&added)
	return added, err
}

// RemoveRevokedAPIKey takes back a row no revoke came of, if nobody moved it.
func (s *Store) RemoveRevokedAPIKey(ctx context.Context, row domain.RevokedAPIKey) error {
	_, err := s.db.ExecContext(ctx, removeRevokedAPIKeySQL, row.ProjectID, row.KeyID, row.RevokedAt.UTC())
	return err
}

// RevokedAPIKeys lists the keys revoked at or after since.
func (s *Store) RevokedAPIKeys(ctx context.Context, since time.Time) ([]domain.RevokedAPIKey, error) {
	rows, err := s.db.QueryContext(ctx, revokedAPIKeysSQL, since.UTC())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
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
