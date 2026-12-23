package accountdelete

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// PendingKind is why an account that is off for deletion can, or can no longer, be kept.
type PendingKind int

const (
	// NotPending: no deletion is why the account is off (a suspension wins when both hold).
	NotPending PendingKind = iota
	// PendingCancellable: the mailed cancel link still works.
	PendingCancellable
	// PendingFinal: being deleted, with no cancel link: delete now, a staff deletion, or the grace is over.
	PendingFinal
)

const awaitingDeletionSQL = `SELECT NOT delete_now AND cancel_hash IS NOT NULL AND (due_at > now() OR link_owed) FROM account_deletions WHERE user_id = $1 AND status = 'pending' AND NOT EXISTS (SELECT 1 FROM abuse_suspensions WHERE user_id = $1)`

// AwaitingDeletion reports whether the account is off because it is queued for
// deletion, and whether its holder can still cancel.
func (s *PostgresStore) AwaitingDeletion(ctx context.Context, userID string) (PendingKind, error) {
	var cancellable bool
	err := s.db.QueryRowContext(ctx, awaitingDeletionSQL, userID).Scan(&cancellable)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return NotPending, nil
	case err != nil:
		return NotPending, fmt.Errorf("read whether the account awaits deletion: %w", err)
	case cancellable:
		return PendingCancellable, nil
	}
	return PendingFinal, nil
}
