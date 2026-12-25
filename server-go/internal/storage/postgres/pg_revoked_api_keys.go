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
	// A row refuses tokens to the later of its two times; GREATEST passes over an absent one.
	revokedAPIKeysSQL  = `SELECT project_id, key_id, GREATEST(revoked_at, tokens_refused_to) FROM revoked_api_keys WHERE revoked_at >= $1 OR tokens_refused_to >= $1 ORDER BY project_id, key_id`
	stampRevokedKeySQL = `INSERT INTO revoked_api_keys (project_id, key_id, revoked_at, tokens_refused_to) VALUES ($1, $2, $3, $4)
		ON CONFLICT (project_id, key_id) DO UPDATE SET revoked_at = GREATEST(revoked_api_keys.revoked_at, EXCLUDED.revoked_at),
		tokens_refused_to = GREATEST(revoked_api_keys.tokens_refused_to, EXCLUDED.tokens_refused_to)`
)

func wholeRevokedKey(row domain.RevokedAPIKey) error {
	if row.ProjectID == "" || row.KeyID <= 0 || row.RevokedAt.IsZero() {
		return errors.New("a revoked key needs its project, key and time")
	}
	return nil
}

// StampRevokedAPIKey refuses a key's tokens to refusedTo and leaves the time of
// its revoke, row.RevokedAt, as the record a restore compares with (EXC-1292).
func (s *Store) StampRevokedAPIKey(ctx context.Context, row domain.RevokedAPIKey, refusedTo time.Time) error {
	if err := wholeRevokedKey(row); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, stampRevokedKeySQL, row.ProjectID, row.KeyID, row.RevokedAt.UTC(), refusedTo.UTC())
	return err
}

// RecordRevokedAPIKey puts a revoked key on the list (EXC-1221) and says
// whether it was not there before.
func (s *Store) RecordRevokedAPIKey(ctx context.Context, row domain.RevokedAPIKey) (bool, error) {
	if err := wholeRevokedKey(row); err != nil {
		return false, err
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
