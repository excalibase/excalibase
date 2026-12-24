package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

var _ storage.ServerlessHoldStore = (*Store)(nil)

const putServerlessHoldSQL = `INSERT INTO serverless_holds (project_id, owner, expires_at)
VALUES ($1, $2, NOW() + $3 * INTERVAL '1 millisecond')
ON CONFLICT (project_id, owner) DO UPDATE SET expires_at = EXCLUDED.expires_at`

const deleteServerlessHoldSQL = `DELETE FROM serverless_holds WHERE project_id = $1 AND owner = $2`

const serverlessHeldSQL = `SELECT EXISTS (SELECT 1 FROM serverless_holds WHERE project_id = $1 AND expires_at > NOW())`

// PutServerlessHold records or renews owner's hold on the project (EXC-1164).
func (s *Store) PutServerlessHold(ctx context.Context, projectID, owner string, ttl time.Duration) error {
	if projectID == "" || owner == "" || ttl <= 0 {
		return errors.New("serverless hold: a project, an owner and a duration are required")
	}
	if _, err := s.db.ExecContext(ctx, putServerlessHoldSQL, projectID, owner, ttl.Milliseconds()); err != nil {
		return fmt.Errorf("put serverless hold: %w", err)
	}
	return nil
}

// DeleteServerlessHold ends owner's hold.
func (s *Store) DeleteServerlessHold(ctx context.Context, projectID, owner string) error {
	if _, err := s.db.ExecContext(ctx, deleteServerlessHoldSQL, projectID, owner); err != nil {
		return fmt.Errorf("delete serverless hold: %w", err)
	}
	return nil
}

// ServerlessHeld reports whether a live hold is on the project.
func (s *Store) ServerlessHeld(ctx context.Context, projectID string) (bool, error) {
	var held bool
	if err := s.db.QueryRowContext(ctx, serverlessHeldSQL, projectID).Scan(&held); err != nil {
		return false, fmt.Errorf("read serverless holds: %w", err)
	}
	return held, nil
}
