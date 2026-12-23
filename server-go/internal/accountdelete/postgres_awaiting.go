package accountdelete

import (
	"context"
	"fmt"
)

const awaitingDeletionSQL = `SELECT EXISTS (SELECT 1 FROM account_deletions WHERE user_id = $1 AND status = 'pending') AND NOT EXISTS (SELECT 1 FROM abuse_suspensions WHERE user_id = $1)`

// AwaitingDeletion reports whether the account is off only because it is
// queued for deletion.
func (s *PostgresStore) AwaitingDeletion(ctx context.Context, userID string) (bool, error) {
	var waiting bool
	if err := s.db.QueryRowContext(ctx, awaitingDeletionSQL, userID).Scan(&waiting); err != nil {
		return false, fmt.Errorf("read whether the account awaits deletion: %w", err)
	}
	return waiting, nil
}
