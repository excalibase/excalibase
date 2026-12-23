package accountdelete

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

const (
	// owedLinkWhere is a holder's own waiting deletion that has no cancel link and is not suspended.
	owedLinkWhere    = `status = 'pending' AND requested_by = 'self' AND NOT delete_now AND cancel_hash IS NULL AND due_at > now() AND NOT EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = account_deletions.user_id)`
	owedLinksSQL     = `SELECT user_id FROM account_deletions WHERE ` + owedLinkWhere + ` ORDER BY user_id`
	claimOwedLinkSQL = `UPDATE account_deletions SET cancel_hash = $2 WHERE user_id = $1 AND ` + owedLinkWhere + ` RETURNING (SELECT email FROM users u WHERE u.id = account_deletions.user_id), due_at`
)

func (s *PostgresStore) OwedCancelLinks(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, owedLinksSQL)
	if err != nil {
		return nil, fmt.Errorf("list owed cancel links: %w", err)
	}
	defer rows.Close()
	var owed []string
	for rows.Next() {
		var userID string
		if err := rows.Scan(&userID); err != nil {
			return nil, err
		}
		owed = append(owed, userID)
	}
	return owed, rows.Err()
}

func (s *PostgresStore) ClaimCancelLink(ctx context.Context, userID, cancelHash string) (string, time.Time, bool, error) {
	var email string
	var dueAt time.Time
	err := s.db.QueryRowContext(ctx, claimOwedLinkSQL, userID, cancelHash).Scan(&email, &dueAt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", time.Time{}, false, nil
	}
	if err != nil {
		return "", time.Time{}, false, fmt.Errorf("claim a cancel link: %w", err)
	}
	return email, dueAt, true, nil
}
